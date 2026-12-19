package proxy

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed china-domains.txt
var chinaDomains string

// RoutingRules holds user-defined domain routing overrides applied across PAC, Global ProxyOverride, and NO_PROXY.
type RoutingRules struct {
	DirectDomains []string // force DIRECT (matches exact domain and all subdomains; highest priority)
	ProxyDomains  []string // force PROXY (matches exact domain and all subdomains; overrides built-in China list)
}

// Normalize returns a deduplicated, sanitized copy of RoutingRules.
func (r RoutingRules) Normalize() RoutingRules {
	return RoutingRules{
		DirectDomains: NormalizeDomainList(r.DirectDomains),
		ProxyDomains:  NormalizeDomainList(r.ProxyDomains),
	}
}

// SanitizeDomainRule normalizes a user-entered domain/IP rule (stripping URL schemes, paths, ports,
// leading wildcards/dots, and rejecting invalid characters so generated PAC JS and OS bypass lists
// can never be injected or malformed).
func SanitizeDomainRule(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "#") {
		return ""
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndexByte(s, '@'); idx >= 0 {
		s = s[idx+1:]
	}
	if h, port, err := net.SplitHostPort(s); err == nil && h != "" && isAllDigits(port) {
		s = h
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	s = strings.TrimPrefix(s, "*.")
	s = strings.Trim(s, ".")
	if s == "" || len(s) > 253 {
		return ""
	}
	// Accept canonical IPv4 / IPv6 literals directly.
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	// Hostnames must not contain colons (rejects malformed IPv6 or port fragments).
	if strings.ContainsRune(s, ':') {
		return ""
	}
	// Validate each dot-separated label strictly (prevents flag injection like "-foo" and invalid syntax).
	labels := strings.Split(s, ".")
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > 63 {
			return ""
		}
		if lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return ""
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
			if !ok {
				return ""
			}
		}
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ParseDomainRules splits newline-, comma-, semicolon-, or whitespace-separated domain rules and sanitizes them.
func ParseDomainRules(raw string) []string {
	var items []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ';' || r == '，' || r == '；' || r == ' ' || r == '\t'
		}) {
			if clean := SanitizeDomainRule(tok); clean != "" {
				items = append(items, clean)
			}
		}
	}
	return NormalizeDomainList(items)
}

// NormalizeDomainList sanitizes, deduplicates, and preserves stable order for domain rules.
func NormalizeDomainList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if clean := SanitizeDomainRule(raw); clean != "" && !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	return out
}

// FormatDomainRules renders a domain rule slice as clean newline-separated text for UI editing.
func FormatDomainRules(list []string) string {
	return strings.Join(NormalizeDomainList(list), "\n")
}

// MatchesDirect reports whether host matches any configured custom DirectDomains (exact or subdomain for domains, exact-only for IP literals).
func (r RoutingRules) MatchesDirect(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	h = strings.TrimRight(h, ".")
	if h == "" {
		return false
	}
	ip := net.ParseIP(h)
	if ip != nil {
		h = ip.String()
	}
	for _, raw := range r.DirectDomains {
		d := SanitizeDomainRule(raw)
		if d == "" {
			continue
		}
		if ip != nil {
			if h == d {
				return true
			}
			continue
		}
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// BuildNOProxy formats a standard NO_PROXY / no_proxy string combining loopback addresses with custom direct domains.
func BuildNOProxy(directDomains []string) string {
	entries := []string{"localhost", "127.0.0.1", "::1"}
	seen := map[string]bool{
		"localhost": true,
		"127.0.0.1": true,
		"::1":       true,
	}
	for _, d := range NormalizeDomainList(directDomains) {
		if !seen[d] {
			seen[d] = true
			entries = append(entries, d)
		}
		// Add leading-dot subdomain pattern (.example.com / .corp) for domain rules (skip IP literals & localhost).
		if net.ParseIP(d) == nil && !strings.Contains(d, ":") && d != "localhost" {
			sub := "." + d
			if !seen[sub] {
				seen[sub] = true
				entries = append(entries, sub)
			}
		}
	}
	return strings.Join(entries, ",")
}

// BuildPAC renders a compact PAC script with default built-in rules (backward-compatible helper).
func BuildPAC(proxyAddr string) []byte {
	return BuildPACWithRules(proxyAddr, RoutingRules{})
}

// BuildPACWithRules renders a compact PAC script honoring user custom rules first:
//  1. Localhost / private LAN -> DIRECT
//  2. Custom DirectDomains (exact + subdomains) -> DIRECT
//  3. Custom ProxyDomains (exact + subdomains) -> PROXY
//  4. Built-in .cn / mainland-China domains -> DIRECT
//  5. All other destinations -> PROXY
func BuildPACWithRules(proxyAddr string, rules RoutingRules) []byte {
	norm := rules.Normalize()
	groups := map[string][]string{}
	for _, d := range strings.Split(chinaDomains, "\n") {
		d = strings.ToLower(strings.TrimSpace(d))
		i := strings.LastIndexByte(d, '.')
		if i > 0 && i < len(d)-1 && strings.Trim(d, "abcdefghijklmnopqrstuvwxyz0123456789.-_") == "" {
			groups[d[i+1:]] = append(groups[d[i+1:]], d[:i])
		}
	}
	tlds := make([]string, 0, len(groups))
	for tld := range groups {
		tlds = append(tlds, tld)
	}
	sort.Strings(tlds)

	cdMap := make(map[string]int, len(norm.DirectDomains))
	for _, d := range norm.DirectDomains {
		cdMap[d] = 1
	}
	cpMap := make(map[string]int, len(norm.ProxyDomains))
	for _, d := range norm.ProxyDomains {
		cpMap[d] = 1
	}
	cdJSON, _ := json.Marshal(cdMap)
	cpJSON, _ := json.Marshal(cpMap)
	proxyJSON, _ := json.Marshal("PROXY " + proxyAddr)

	var b strings.Builder
	b.WriteString("var D={};\n(function(T){\n")
	b.WriteString(" for (var g = 0; g < T.length; g += 2) {\n")
	b.WriteString("  var s = T[g + 1], n = s.length, i = 0, w = '';\n")
	b.WriteString("  while (i < n) {\n")
	b.WriteString("   var j = i + 1, c;\n")
	b.WriteString("   while (j < n && ((c = s.charCodeAt(j)) < 65 || c > 90)) j++;\n")
	b.WriteString("   w = w.substring(0, s.charCodeAt(i) - 65) + s.substring(i + 1, j);\n")
	b.WriteString("   D[w + '.' + T[g]] = 1;\n")
	b.WriteString("   i = j;\n")
	b.WriteString("  }\n }\n})([")
	for i, tld := range tlds {
		names := groups[tld]
		sort.Strings(names)
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + tld + `","`)
		prev := ""
		for _, name := range names {
			k := 0
			for k < len(prev) && k < len(name) && k < 25 && prev[k] == name[k] {
				k++
			}
			b.WriteByte(byte('A' + k))
			b.WriteString(name[k:])
			prev = name
		}
		b.WriteByte('"')
	}
	b.WriteString("]);\n")
	fmt.Fprintf(&b, "var CD=%s;\nvar CP=%s;\nvar P=%s;\n", string(cdJSON), string(cpJSON), string(proxyJSON))
	b.WriteString("function matchMap(m, host, isIP) {\n")
	b.WriteString(" if (m[host] === 1) return true;\n")
	b.WriteString(" if (isIP) return false;\n")
	b.WriteString(" var parts = host.split('.');\n")
	b.WriteString(" for (var i = 1; i < parts.length; i++) { if (m[parts.slice(i).join('.')] === 1) return true; }\n")
	b.WriteString(" return false;\n}\n")
	b.WriteString("function FindProxyForURL(url, host) {\n")
	b.WriteString(" host = host.toLowerCase().replace(/^\\[|\\]$/g, '').replace(/\\.+$/, '');\n")
	b.WriteString(" var isIPv4 = /^(25[0-5]|2[0-4]\\d|1?\\d?\\d)(\\.(25[0-5]|2[0-4]\\d|1?\\d?\\d)){3}$/.test(host);\n")
	b.WriteString(" var isIPv6 = host.indexOf(':') >= 0;\n")
	b.WriteString(" var isIP = isIPv4 || isIPv6;\n")
	b.WriteString(" if ((!isIP && host.indexOf('.') < 0) || host === 'localhost') return 'DIRECT';\n")
	b.WriteString(" if (isIPv4 && /^(127\\.|10\\.|192\\.168\\.|172\\.(1[6-9]|2[0-9]|3[01])\\.|169\\.254\\.)/.test(host)) return 'DIRECT';\n")
	b.WriteString(" if (isIPv6 && (host === '::1' || /^(fe[89ab][0-9a-f]:|f[cd][0-9a-f]{2}:)/i.test(host))) return 'DIRECT';\n")
	b.WriteString(" if (matchMap(CD, host, isIP)) return 'DIRECT';\n")
	b.WriteString(" if (matchMap(CP, host, isIP)) return P;\n")
	b.WriteString(" if (isIP) return P;\n")
	b.WriteString(" if (/\\.(cn|arpa)$/.test(host)) return 'DIRECT';\n")
	b.WriteString(" var p = host.split('.');\n")
	b.WriteString(" for (var i = p.length - 2; i >= 0; i--) { if (D[p.slice(i).join('.')] === 1) return 'DIRECT'; }\n")
	b.WriteString(" return P;\n}\n")
	return []byte(b.String())
}

// PACServer hosts /proxy.pac on a loopback address and supports hot-updating the target HTTP proxy address and custom rules.
type PACServer struct {
	mu            sync.RWMutex
	addr          string
	baseURL       string
	httpProxyAddr string
	rules         RoutingRules
	version       int64
	payload       []byte
	srv           *http.Server
	ln            net.Listener
}

// StartPACServer binds a loopback PAC listener serving /proxy.pac.
// If listenAddr is already occupied, it automatically falls back to a nearby free loopback port.
func StartPACServer(listenAddr, httpProxyAddr string, rules ...RoutingRules) (*PACServer, error) {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("PAC 监听地址必须为本机回环地址（如 127.0.0.1:10810）")
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		freeAddr, _, ferr := ResolveAvailableAddr(listenAddr, nil)
		if ferr != nil {
			return nil, fmt.Errorf("PAC 端口被占用（%s）: %w", listenAddr, err)
		}
		ln, err = net.Listen("tcp", freeAddr)
		if err != nil {
			return nil, fmt.Errorf("PAC 监听失败（%s）: %w", freeAddr, err)
		}
	}
	var initRules RoutingRules
	if len(rules) > 0 {
		initRules = rules[0].Normalize()
	}
	actualAddr := ln.Addr().String()
	ps := &PACServer{
		addr:          actualAddr,
		baseURL:       "http://" + actualAddr + "/proxy.pac",
		httpProxyAddr: httpProxyAddr,
		rules:         initRules,
		version:       1,
		payload:       BuildPACWithRules(httpProxyAddr, initRules),
		ln:            ln,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /proxy.pac", func(w http.ResponseWriter, r *http.Request) {
		ps.mu.RLock()
		body := ps.payload
		ps.mu.RUnlock()
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		_, _ = w.Write(body)
	})
	ps.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	go func() {
		_ = ps.srv.Serve(ln)
	}()
	return ps, nil
}

// URL returns the active PAC script URL with a cache-busting query parameter (?v=N)
// so Windows WinINet / Chrome / Edge immediately reload updated rules.
func (p *PACServer) URL() string {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.version <= 1 {
		return p.baseURL
	}
	return fmt.Sprintf("%s?v=%d", p.baseURL, p.version)
}

// UpdateProxy regenerates the PAC script for a new HTTP proxy listen address while preserving rules.
func (p *PACServer) UpdateProxy(httpProxyAddr string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.httpProxyAddr = httpProxyAddr
	p.version++
	p.payload = BuildPACWithRules(p.httpProxyAddr, p.rules)
	p.mu.Unlock()
}

// Update regenerates the PAC script for a new HTTP proxy address and custom routing rules, bumping URL version.
func (p *PACServer) Update(httpProxyAddr string, rules RoutingRules) {
	if p == nil {
		return
	}
	norm := rules.Normalize()
	p.mu.Lock()
	if httpProxyAddr != "" {
		p.httpProxyAddr = httpProxyAddr
	}
	p.rules = norm
	p.version++
	p.payload = BuildPACWithRules(p.httpProxyAddr, p.rules)
	p.mu.Unlock()
}

// Close shuts down the PAC HTTP server.
func (p *PACServer) Close() {
	if p == nil {
		return
	}
	if p.srv != nil {
		_ = p.srv.Close()
	}
	if p.ln != nil {
		_ = p.ln.Close()
	}
}
