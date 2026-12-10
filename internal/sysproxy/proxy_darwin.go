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
		s.PAC = fields(pac)["Enabled"]
		discovery, e := network("-getproxyautodiscovery", name)
		if e != nil {
			return nil, e
		}
		s.Discovery = fields(discovery)["Auto Proxy Discovery"]
		all = append(all, s)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("未找到已启用的网络服务")
	}
	return json.Marshal(all)
}
func (b macBackend) Enable(addr string) error {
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
	for _, s := range all {
		for _, kind := range []string{"webproxy", "securewebproxy"} {
			if _, e = network("-set"+kind, s.Name, host, port); e != nil {
				return e
			}
			if _, e = network("-set"+kind+"state", s.Name, "on"); e != nil {
				return e
			}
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
			port := p.Port
			if port == "" {
				port = "0"
			}
			if _, e := network("-set"+kind, s.Name, p.Server, port); e != nil {
				return e
			}
			if _, e := network("-set"+kind+"state", s.Name, on(p.Enabled)); e != nil {
				return e
			}
		}
		if _, e := network("-setautoproxystate", s.Name, on(s.PAC)); e != nil {
			return e
		}
		if _, e := network("-setproxyautodiscovery", s.Name, on(s.Discovery)); e != nil {
			return e
		}
	}
	return nil
}
