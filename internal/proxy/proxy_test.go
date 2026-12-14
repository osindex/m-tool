package proxy

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseStandardURIsAndBase64Sub(t *testing.T) {
	sip002User := base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:my-secret"))
	legacy := base64.StdEncoding.EncodeToString([]byte("aes-128-cfb:pass123@10.0.0.2:8388"))
	raw := strings.Join([]string{
		"# comment",
		"vless://11111111-2222-3333-4444-555555555555@10.0.0.9:443?security=tls&sni=example.com&type=ws&path=%2Fws#TokyoVLESS",
		"ss://" + sip002User + "@10.0.0.1:443#Tokyo%20AEAD",
		"ss://" + legacy + "#OsakaLegacy",
		"socks5://alice:bob@10.0.0.3:1080#SocksNode",
		"http://10.0.0.4:8080#HTTPNode",
	}, "\n")

	f := filepath.Join(t.TempDir(), "sub.txt")
	if err := os.WriteFile(f, []byte(base64.StdEncoding.EncodeToString([]byte(raw))), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, pref, err := LoadFromFile(f)
	if err != nil {
		t.Fatalf("LoadFromFile base64 sub: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("expected 5 entries, got %d", len(entries))
	}
	if pref.Node.Name != "TokyoVLESS" || pref.Node.Protocol != "vless" || pref.Node.Security != "tls" || pref.Node.Network != "ws" || pref.Node.WSPath != "/ws" {
		t.Fatalf("unexpected first vless entry: %+v", pref.Node)
	}
	if entries[1].Node.Name != "Tokyo AEAD" || entries[1].Node.Protocol != "ss" || entries[1].Node.Method != "aes-256-gcm" {
		t.Fatalf("unexpected ss entry: %+v", entries[1].Node)
	}
	if entries[3].Node.Protocol != "socks5" || entries[3].Node.Username != "alice" || entries[3].Node.Password != "bob" {
		t.Fatalf("unexpected socks5 entry: %+v", entries[3].Node)
	}
}

func TestStandardVLESSGatewayEndToEnd(t *testing.T) {
	const testUUID = "11111111-2222-3333-4444-555555555555"
	wantUUID, err := ParseUUIDBytes(testUUID)
	if err != nil {
		t.Fatal(err)
	}

	// Local HTTP target server
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello-standard-vless")
	}))
	defer target.Close()

	// Minimal standard VLESS v0 TCP upstream server
	vlessLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vlessLn.Close()

	go func() {
		for {
			c, aerr := vlessLn.Accept()
			if aerr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var hdr [18]byte
				if _, err := io.ReadFull(conn, hdr[:]); err != nil {
					return
				}
				if hdr[0] != 0x00 || string(hdr[1:17]) != string(wantUUID[:]) {
					return
				}
				if hdr[17] > 0 {
					_, _ = io.CopyN(io.Discard, conn, int64(hdr[17]))
				}
				var cmd [4]byte
				if _, err := io.ReadFull(conn, cmd[:]); err != nil || cmd[0] != 0x01 {
					return
				}
				port := int(binary.BigEndian.Uint16(cmd[1:3]))
				var host string
				switch cmd[3] {
				case 1:
					var ip [4]byte
					if _, err := io.ReadFull(conn, ip[:]); err != nil {
						return
					}
					host = net.IP(ip[:]).String()
				case 2:
					var l [1]byte
					if _, err := io.ReadFull(conn, l[:]); err != nil {
						return
					}
					b := make([]byte, int(l[0]))
					if _, err := io.ReadFull(conn, b); err != nil {
						return
					}
					host = string(b)
				case 3:
					var ip [16]byte
					if _, err := io.ReadFull(conn, ip[:]); err != nil {
						return
					}
					host = net.IP(ip[:]).String()
				default:
					return
				}
				up, derr := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)), 3*time.Second)
				if derr != nil {
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{0x00, 0x00})
				go func() { _, _ = io.Copy(up, conn) }()
				_, _ = io.Copy(conn, up)
			}(c)
		}
	}()

	host, portStr, _ := net.SplitHostPort(vlessLn.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	home := t.TempDir()
	mgr := NewManager(home, nil, nil)
	defer mgr.Close()

	node, err := ParseStandardURI(fmt.Sprintf("vless://%s@%s:%d?security=none&type=tcp#LocalVLESS", testUUID, host, port))
	if err != nil {
		t.Fatalf("ParseStandardURI vless: %v", err)
	}
	entry := Entry{ID: "test-vless", SourceName: "test", SourceKind: "uri", Node: node}

	if err := mgr.Start(entry, StartOptions{
		Mode:        ModeLocal,
		SOCKSListen: "127.0.0.1:0",
		HTTPListen:  "127.0.0.1:0",
		PACListen:   "127.0.0.1:0",
	}); err != nil {
		t.Fatalf("mgr.Start vless: %v", err)
	}
	snap := mgr.Snapshot()
	proxyURL, _ := url.Parse("http://" + snap.HTTPAddr)
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("HTTP GET via VLESS gateway failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello-standard-vless" {
		t.Fatalf("unexpected VLESS response body: %q", string(body))
	}
}

func TestStandardGatewayForwardsThroughHTTPUpstream(t *testing.T) {
	// Target server
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello-standard-proxy")
	}))
	defer target.Close()

	// Minimal upstream HTTP CONNECT proxy server
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		dst, err := net.DialTimeout("tcp", r.Host, 3*time.Second)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			dst.Close()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			dst.Close()
			return
		}
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			defer dst.Close()
			defer clientConn.Close()
			_, _ = io.Copy(dst, clientConn)
		}()
		go func() {
			defer dst.Close()
			defer clientConn.Close()
			_, _ = io.Copy(clientConn, dst)
		}()
	}))
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	upHost, upPortStr, _ := net.SplitHostPort(upURL.Host)
	var upPort int
	_, _ = fmt.Sscanf(upPortStr, "%d", &upPort)

	home := t.TempDir()
	mgr := NewManager(home, nil, nil)
	defer mgr.Close()

	entry := Entry{
		ID:         "test-http",
		SourceName: "test",
		SourceKind: "uri",
		Node: Node{
			Name:     "LocalUpstreamHTTP",
			Protocol: "http",
			Host:     upHost,
			Port:     upPort,
		},
	}

	if err := mgr.Start(entry, StartOptions{
		Mode:        ModeLocal,
		SOCKSListen: "127.0.0.1:0",
		HTTPListen:  "127.0.0.1:0",
		PACListen:   "127.0.0.1:0",
	}); err != nil {
		t.Fatalf("mgr.Start: %v", err)
	}
	snap := mgr.Snapshot()
	if !snap.Running {
		t.Fatalf("expected manager running")
	}

	// Send real HTTP request through MCore's local HTTP proxy -> upstream HTTP CONNECT -> target!
	proxyURL, _ := url.Parse("http://" + snap.HTTPAddr)
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("HTTP GET via standard gateway failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello-standard-proxy" {
		t.Fatalf("unexpected response body: %q", string(body))
	}
}

// TestHelperMockPluginProcess acts as a real external plugin subprocess when invoked with
// MCORE_MOCK_PLUGIN=1 during TestExternalPluginHostLifecycle.
func TestHelperMockPluginProcess(t *testing.T) {
	if os.Getenv("MCORE_MOCK_PLUGIN") != "1" {
		return
	}
	// Locate "--" separator passed after -test.run=...
	var args []string
	for i, a := range os.Args {
		if a == "--" && i+1 < len(os.Args) {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) == 0 {
		os.Exit(2)
	}
	switch args[0] {
	case "parse":
		out := map[string]any{
			"preferred":   "PluginNode-01",
			"source_kind": "mock-custom",
			"nodes": []map[string]any{
				{
					"name":     "PluginNode-01",
					"region":   "SG",
					"isp":      "CustomISP",
					"protocol": "custom-proto",
					"host":     "127.0.0.1",
					"port":     29999,
					"method":   "custom-cipher",
				},
			},
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
		os.Exit(0)
	case "probe":
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":     true,
			"millis": 42,
			"status": 204,
		})
		os.Exit(0)
	case "start":
		fmt.Println("READY")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

func TestExternalPluginHostLifecycle(t *testing.T) {
	home := t.TempDir()
	pluginDir := filepath.Join(home, "plugins", "mockproto")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create a tiny platform wrapper script that re-invokes our test binary as the plugin!
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var wrapperName, wrapperBody string
	if runtime.GOOS == "windows" {
		wrapperName = "mock-plugin.cmd"
		wrapperBody = fmt.Sprintf("@echo off\r\nset MCORE_MOCK_PLUGIN=1\r\n\"%s\" -test.run=^TestHelperMockPluginProcess$ -- %%*\r\n", testExe)
	} else {
		wrapperName = "mock-plugin.sh"
		wrapperBody = fmt.Sprintf("#!/bin/sh\nMCORE_MOCK_PLUGIN=1 exec \"%s\" -test.run='^TestHelperMockPluginProcess$' -- \"$@\"\n", testExe)
	}
	wrapperPath := filepath.Join(pluginDir, wrapperName)
	if err := os.WriteFile(wrapperPath, []byte(wrapperBody), 0o755); err != nil {
		t.Fatal(err)
	}

	manifest := PluginManifest{
		ID:          "mockproto",
		Name:        "Mock Custom Protocol",
		Version:     "1.0.0",
		Description: "Test external plugin",
		Binary:      wrapperName,
		Extensions:  []string{".custom"},
	}
	mBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), mBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Custom file format that built-in standard parser rejects, delegated cleanly to plugin!
	customFile := filepath.Join(home, "proxies", "private.custom")
	if err := os.MkdirAll(filepath.Dir(customFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customFile, []byte("CUSTOM-FORMAT-HEADER\nrow1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cat := LoadCatalog(home, "", nil, nil)
	if len(cat.Plugins) != 1 || cat.Plugins[0].Manifest.ID != "mockproto" {
		t.Fatalf("expected 1 discovered plugin, got %+v", cat.Plugins)
	}
	if len(cat.Entries) != 1 || cat.Entries[0].PluginID != "mockproto" || cat.Entries[0].Node.Name != "PluginNode-01" {
		t.Fatalf("expected plugin-parsed entry, got %+v", cat.Entries)
	}

	// Verify plugin probe
	dur, status, err := ProbeLatency(context.Background(), home, cat.Entries[0], "")
	if err != nil || dur != 42*time.Millisecond || status != 204 {
		t.Fatalf("unexpected plugin probe result: dur=%v status=%d err=%v", dur, status, err)
	}

	// Verify plugin start -> READY -> clean stop
	mgr := NewManager(home, nil, nil)
	defer mgr.Close()
	if err := mgr.Start(cat.Entries[0], StartOptions{
		Mode:        ModeLocal,
		SOCKSListen: "127.0.0.1:0",
		HTTPListen:  "127.0.0.1:0",
		PACListen:   "127.0.0.1:0",
	}); err != nil {
		t.Fatalf("mgr.Start plugin: %v", err)
	}
	if !mgr.Snapshot().Running {
		t.Fatalf("expected plugin gateway running")
	}
	if err := mgr.Stop(); err != nil {
		t.Fatalf("mgr.Stop: %v", err)
	}
	if mgr.Snapshot().Running {
		t.Fatalf("expected plugin gateway stopped")
	}
}

func TestStandardParserRejectsVLESSRealityForPluginDelegation(t *testing.T) {
	dir := t.TempDir()

	// 1. VLESS+REALITY+Vision URI must NOT be swallowed by built-in parser so mihomo plugin handles it.
	uriFile := filepath.Join(dir, "reality.txt")
	uri := "vless://11111111-2222-4333-8444-555555555555@198.51.100.10:24444?encryption=none&type=tcp&security=reality&sni=www.microsoft.com&fp=chrome&pbk=test-pbk&sid=01020304&flow=xtls-rprx-vision#Reality-Node\n"
	if err := os.WriteFile(uriFile, []byte(uri), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadStandardFile(uriFile); err == nil {
		t.Fatalf("expected built-in standard parser to reject VLESS REALITY URI for plugin delegation")
	}

	// 2. Clash/Mihomo JSON with reality-opts + flow must also be delegated to external plugins.
	jsonFile := filepath.Join(dir, "magpie.json")
	rawJSON := `{"proxies":[{"name":"Reality-JSON","type":"vless","server":"198.51.100.10","port":24444,"uuid":"11111111-2222-4333-8444-555555555555","network":"tcp","tls":true,"flow":"xtls-rprx-vision","reality-opts":{"public-key":"test-pbk","short-id":"01020304"}}]}`
	if err := os.WriteFile(jsonFile, []byte(rawJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadStandardFile(jsonFile); err == nil {
		t.Fatalf("expected built-in standard parser to reject Clash JSON VLESS REALITY node for plugin delegation")
	}
}

func TestPluginDirsIncludesMacOSBundleResources(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	exe := filepath.Join(root, "MCore.app", "Contents", "MacOS", "MCore")
	wantResources := filepath.Join(root, "MCore.app", "Contents", "Resources", "plugins")

	dirs := pluginDirsFor(home, exe, root)
	found := false
	for _, d := range dirs {
		if strings.EqualFold(filepath.Clean(d), filepath.Clean(wantResources)) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected macOS bundle Resources/plugins dir %q in %v", wantResources, dirs)
	}
	// User home plugins dir must still have higher priority than bundled Resources/plugins.
	wantHome := filepath.Join(home, "plugins")
	if len(dirs) == 0 || !strings.EqualFold(filepath.Clean(dirs[0]), filepath.Clean(wantHome)) {
		t.Fatalf("expected home plugins dir %q first for user override priority, got %v", wantHome, dirs)
	}
}
