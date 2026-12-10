package proxy

import (
	_ "embed"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed china-domains.txt
var chinaDomains string

// BuildPAC renders a compact PAC script: mainland-China and private destinations
// connect directly; all other destinations route via the local HTTP proxy.
func BuildPAC(proxyAddr string) []byte {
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
	b.WriteString("]);\nfunction FindProxyForURL(url, host) {\n")
	b.WriteString(" host = host.toLowerCase();\n")
	b.WriteString(" if (host.indexOf('.') < 0 || host === 'localhost') return 'DIRECT';\n")
	b.WriteString(" if (/^(127\\.|10\\.|192\\.168\\.|172\\.(1[6-9]|2[0-9]|3[01])\\.|169\\.254\\.|\\[?::1)/.test(host)) return 'DIRECT';\n")
	b.WriteString(" if (/\\.(cn|arpa)$/.test(host)) return 'DIRECT';\n")
	b.WriteString(" var p = host.split('.');\n")
	b.WriteString(" for (var i = p.length - 2; i >= 0; i--) { if (D[p.slice(i).join('.')] === 1) return 'DIRECT'; }\n")
	fmt.Fprintf(&b, " return 'PROXY %s';\n}\n", proxyAddr)
	return []byte(b.String())
}

// PACServer hosts /proxy.pac on a loopback address and supports hot-updating the target HTTP proxy address.
type PACServer struct {
	mu      sync.RWMutex
	addr    string
	url     string
	payload []byte
	srv     *http.Server
	ln      net.Listener
}

// StartPACServer binds a loopback PAC listener serving /proxy.pac.
// If listenAddr is already occupied, it automatically falls back to a nearby free loopback port.
func StartPACServer(listenAddr, httpProxyAddr string) (*PACServer, error) {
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
	actualAddr := ln.Addr().String()
	ps := &PACServer{
		addr:    actualAddr,
		url:     "http://" + actualAddr + "/proxy.pac",
		payload: BuildPAC(httpProxyAddr),
		ln:      ln,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /proxy.pac", func(w http.ResponseWriter, r *http.Request) {
		ps.mu.RLock()
		body := ps.payload
		ps.mu.RUnlock()
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		w.Header().Set("Cache-Control", "no-cache")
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

// URL returns the active PAC script URL.
func (p *PACServer) URL() string {
	if p == nil {
		return ""
	}
	return p.url
}

// UpdateProxy regenerates the PAC script for a new HTTP proxy listen address.
func (p *PACServer) UpdateProxy(httpProxyAddr string) {
	if p == nil {
		return
	}
	body := BuildPAC(httpProxyAddr)
	p.mu.Lock()
	p.payload = body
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
