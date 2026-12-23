package sysproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"
)

type macProxy struct{ Enabled, Server, Port string }
type macService struct {
	Name           string
	HTTP, HTTPS    macProxy
	PAC, Discovery string
	AutoURL        string   `json:",omitempty"`
	Bypass         []string `json:",omitempty"`
	BypassKnown    bool     `json:",omitempty"`
}
type macBackend struct{}

func platformBackend() Backend { return macBackend{} }
func network(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/networksetup", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("networksetup: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return string(out), nil
}
func fields(text string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m
}
func (macBackend) Snapshot() (json.RawMessage, error) {
	list, err := network("-listallnetworkservices")
	if err != nil {
		return nil, err
	}
	var all []macService
	for _, name := range strings.Split(strings.TrimSpace(list), "\n")[1:] {
		name = strings.TrimSpace(name)
		if name == "" || strings.HasPrefix(name, "*") {
			continue
		}
		s := macService{Name: name}
		for i, kind := range []string{"webproxy", "securewebproxy"} {
			text, e := network("-get"+kind, name)
			if e != nil {
				return nil, e
			}
			f := fields(text)
			if f["Authenticated Proxy Enabled"] == "1" {
				return nil, fmt.Errorf("网络服务 %s 使用认证代理，请先手动切换", name)
			}
			p := macProxy{f["Enabled"], f["Server"], f["Port"]}
			if i == 0 {
				s.HTTP = p
			} else {
				s.HTTPS = p
			}
		}
		pac, e := network("-getautoproxyurl", name)
		if e != nil {
			return nil, e
		}
		pacFields := fields(pac)
		s.PAC = pacFields["Enabled"]
		if u := strings.TrimSpace(pacFields["URL"]); u != "" && !strings.EqualFold(u, "(null)") {
			s.AutoURL = u
		}
		discovery, e := network("-getproxyautodiscovery", name)
		if e != nil {
			return nil, e
		}
		s.Discovery = fields(discovery)["Auto Proxy Discovery"]
		bp, berr := network("-getproxybypassdomains", name)
		if berr != nil {
			return nil, berr
		}
		s.BypassKnown = true
		for _, line := range strings.Split(strings.TrimSpace(bp), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "There aren't any") {
				continue
			}
			s.Bypass = append(s.Bypass, line)
		}
		all = append(all, s)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("未找到已启用的网络服务")
	}
	return json.Marshal(all)
}
func sanitizeDarwinBypassEntry(raw string) (entry string, isIP bool, ok bool) {
	d := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(d, "[") && strings.HasSuffix(d, "]") {
		d = d[1 : len(d)-1]
	}
	d = strings.TrimPrefix(d, "*.")
	d = strings.Trim(d, ".")
	if d == "" || len(d) > 253 || strings.EqualFold(d, "empty") {
		return "", false, false
	}
	if ip := net.ParseIP(d); ip != nil {
		return ip.String(), true, true
	}
	if strings.ContainsRune(d, ':') {
		return "", false, false
	}
	for _, lbl := range strings.Split(d, ".") {
		if len(lbl) == 0 || len(lbl) > 63 || lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return "", false, false
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				return "", false, false
			}
		}
	}
	return d, false, true
}

func (b macBackend) Enable(addr string, bypassDomains []string) error {
	host, port, e := net.SplitHostPort(addr)
	if e != nil {
		return e
	}
	raw, e := b.Snapshot()
	if e != nil {
		return e
	}
	var all []macService
	if e = json.Unmarshal(raw, &all); e != nil {
		return e
	}
	bypass := []string{"localhost", "127.0.0.1", "::1", "*.local", "169.254/16"}
	seen := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "*.local": true, "169.254/16": true}
	for _, rawD := range bypassDomains {
		d, isIP, ok := sanitizeDarwinBypassEntry(rawD)
		if !ok {
			continue
		}
		if !seen[d] {
			seen[d] = true
			bypass = append(bypass, d)
		}
		if !isIP && d != "localhost" {
			sub := "*." + d
			if !seen[sub] {
				seen[sub] = true
				bypass = append(bypass, sub)
			}
		}
	}
	for _, s := range all {
		for _, kind := range []string{"webproxy", "securewebproxy"} {
			if _, e = network("-set"+kind, s.Name, host, port); e != nil {
				return e
			}
			if _, e = network("-set"+kind+"state", s.Name, "on"); e != nil {
				return e
			}
		}
		args := append([]string{"-setproxybypassdomains", s.Name}, bypass...)
		if _, e = network(args...); e != nil {
			return e
		}
		for _, kind := range []string{"autoproxystate", "proxyautodiscovery"} {
			if _, e = network("-set"+kind, s.Name, "off"); e != nil {
				return e
			}
		}
	}
	return nil
}
func (b macBackend) EnablePAC(url string) error {
	raw, e := b.Snapshot()
	if e != nil {
		return e
	}
	var all []macService
	if e = json.Unmarshal(raw, &all); e != nil {
		return e
	}
	for _, s := range all {
		if _, e = network("-setautoproxyurl", s.Name, url); e != nil {
			return e
		}
		if _, e = network("-setautoproxystate", s.Name, "on"); e != nil {
			return e
		}
		for _, kind := range []string{"webproxystate", "securewebproxystate", "proxyautodiscovery"} {
			if _, e = network("-set"+kind, s.Name, "off"); e != nil {
				return e
			}
		}
	}
	return nil
}
func (macBackend) Restore(raw json.RawMessage) error {
	var all []macService
	if e := json.Unmarshal(raw, &all); e != nil {
		return e
	}
	on := func(v string) string {
		if v == "Yes" || v == "On" || v == "1" {
			return "on"
		}
		return "off"
	}
	for _, s := range all {
		for i, kind := range []string{"webproxy", "securewebproxy"} {
			p := s.HTTP
			if i == 1 {
				p = s.HTTPS
			}
			state := on(p.Enabled)
			if state == "on" && strings.TrimSpace(p.Server) != "" {
				port := p.Port
				if port == "" {
					port = "0"
				}
				if _, e := network("-set"+kind, s.Name, p.Server, port); e != nil {
					return e
				}
			}
			if _, e := network("-set"+kind+"state", s.Name, state); e != nil {
				return e
			}
		}
		pacState := on(s.PAC)
		if pacState == "on" && strings.TrimSpace(s.AutoURL) != "" {
			if _, e := network("-setautoproxyurl", s.Name, s.AutoURL); e != nil {
				return e
			}
		} else {
			// Clear stale AutoURL before disabling autoproxystate (macOS -setautoproxyurl implicitly turns state on).
			pacState = "off"
			_, _ = network("-setautoproxyurl", s.Name, "")
		}
		if _, e := network("-setautoproxystate", s.Name, pacState); e != nil {
			return e
		}
		if _, e := network("-setproxyautodiscovery", s.Name, on(s.Discovery)); e != nil {
			return e
		}
		if s.BypassKnown {
			if len(s.Bypass) > 0 {
				args := append([]string{"-setproxybypassdomains", s.Name}, s.Bypass...)
				if _, e := network(args...); e != nil {
					return e
				}
			} else {
				if _, e := network("-setproxybypassdomains", s.Name, "Empty"); e != nil {
					return e
				}
			}
		}
	}
	return nil
}

func (b macBackend) Clear() error {
	raw, e := b.Snapshot()
	if e != nil {
		return e
	}
	var all []macService
	if e = json.Unmarshal(raw, &all); e != nil {
		return e
	}
	for _, s := range all {
		// Clear URL & bypass BEFORE turning *state off, because networksetup -setautoproxyurl re-enables autoproxystate.
		_, _ = network("-setautoproxyurl", s.Name, "")
		_, _ = network("-setproxybypassdomains", s.Name, "Empty")
		for _, kind := range []string{"webproxystate", "securewebproxystate", "autoproxystate", "proxyautodiscovery"} {
			if _, e = network("-set"+kind, s.Name, "off"); e != nil {
				return e
			}
		}
	}
	return nil
}
