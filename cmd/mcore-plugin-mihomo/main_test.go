package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseVLESSRealityVisionURI(t *testing.T) {
	dir := t.TempDir()
	uri := "vless://11111111-2222-4333-8444-555555555555@198.51.100.68:24444?encryption=none&type=tcp&security=reality&sni=www.microsoft.com&fp=chrome&pbk=TEST_PUBLIC_KEY_PLACEHOLDER_1234567890&sid=0102030405060708&flow=xtls-rprx-vision#Demo-Reality-R1"
	p := filepath.Join(dir, "reality.txt")
	if err := os.WriteFile(p, []byte(uri+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	items, kind, err := parseSourceFile(p)
	if err != nil {
		t.Fatalf("parseSourceFile: %v", err)
	}
	if kind != "mihomo:uri" || len(items) != 1 {
		t.Fatalf("unexpected kind=%q len=%d", kind, len(items))
	}
	it := items[0]
	if it.Node.Name != "Demo-Reality-R1" || it.Node.Protocol != "vless" || it.Node.Host != "198.51.100.68" || it.Node.Port != 24444 {
		t.Fatalf("unexpected node: %+v", it.Node)
	}
	if !strings.Contains(it.Node.Method, "reality") || !strings.Contains(it.Node.Method, "vision") {
		t.Fatalf("expected reality+vision in method, got %q", it.Node.Method)
	}
	if it.MihomoObj["flow"] != "xtls-rprx-vision" || it.MihomoObj["servername"] != "www.microsoft.com" || it.MihomoObj["client-fingerprint"] != "chrome" {
		t.Fatalf("unexpected mihomo obj: %+v", it.MihomoObj)
	}
	ro, ok := it.MihomoObj["reality-opts"].(map[string]any)
	if !ok || ro["public-key"] != "TEST_PUBLIC_KEY_PLACEHOLDER_1234567890" || ro["short-id"] != "0102030405060708" || ro["support-x25519mlkem768"] != true {
		t.Fatalf("unexpected reality-opts: %+v", it.MihomoObj["reality-opts"])
	}

	tmpDir, cfgPath, err := writeRuntimeConfig(it, "127.0.0.1:20808", "127.0.0.1:20809", "1.1.1.1:53")
	if err != nil {
		t.Fatalf("writeRuntimeConfig: %v", err)
	}
	defer os.RemoveAll(tmpDir)
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawCfg, &parsed); err != nil {
		t.Fatalf("invalid runtime JSON config: %v", err)
	}
	if parsed["mode"] != "global" {
		t.Fatalf("expected mode=global, got %v", parsed["mode"])
	}
}

func TestParseClashJSONAndYAMLAndMultiURI(t *testing.T) {
	dir := t.TempDir()

	// 1. Clash/Mihomo JSON (magpie-style)
	jsonDoc := `{
		"proxies": [{
			"name": "Test-Reality-JSON",
			"type": "vless",
			"server": "198.51.100.10",
			"port": 24444,
			"uuid": "11111111-2222-4333-8444-555555555555",
			"network": "tcp",
			"tls": true,
			"flow": "xtls-rprx-vision",
			"servername": "www.microsoft.com",
			"client-fingerprint": "chrome",
			"reality-opts": {"public-key": "test-pbk", "short-id": "01020304"}
		}]
	}`
	jp := filepath.Join(dir, "clash.json")
	_ = os.WriteFile(jp, []byte(jsonDoc), 0o600)
	items, kind, err := parseSourceFile(jp)
	if err != nil || kind != "mihomo:json" || len(items) != 1 || items[0].Node.Name != "Test-Reality-JSON" {
		t.Fatalf("parse clash json failed: kind=%q items=%+v err=%v", kind, items, err)
	}

	// 2. Clash YAML with nested reality-opts
	yamlDoc := `mixed-port: 7890
proxies:
  - name: YAML-Reality
    type: vless
    server: 198.51.100.11
    port: 443
    uuid: 11111111-2222-4333-8444-555555555555
    network: tcp
    tls: true
    flow: xtls-rprx-vision
    reality-opts:
      public-key: abc123
      short-id: 0011
`
	yp := filepath.Join(dir, "clash.yaml")
	_ = os.WriteFile(yp, []byte(yamlDoc), 0o600)
	yItems, yKind, err := parseSourceFile(yp)
	if err != nil || yKind != "mihomo:yaml" || len(yItems) != 1 || yItems[0].Node.Name != "YAML-Reality" {
		t.Fatalf("parse clash yaml failed: kind=%q items=%+v err=%v", yKind, yItems, err)
	}
	tmpDir, yCfg, err := writeRuntimeConfig(yItems[0], "127.0.0.1:20818", "127.0.0.1:20819", "")
	if err != nil {
		t.Fatalf("writeRuntimeConfig yaml: %v", err)
	}
	defer os.RemoveAll(tmpDir)
	rawY, _ := os.ReadFile(yCfg)
	if !strings.Contains(string(rawY), "public-key: abc123") || !strings.Contains(string(rawY), "type: socks") {
		t.Fatalf("unexpected yaml runtime config:\n%s", string(rawY))
	}

	// 3. Multi-protocol URI list (trojan + hy2 + vmess)
	vmessJSON := `{"v":"2","ps":"VMess-Demo","add":"198.51.100.12","port":"443","id":"11111111-2222-4333-8444-555555555555","aid":"0","net":"ws","path":"/ws","tls":"tls"}`
	uris := strings.Join([]string{
		"trojan://secretpass@198.51.100.13:443?sni=example.com#Trojan-Demo",
		"hysteria2://hy2pass@198.51.100.14:8443?sni=example.com#HY2-Demo",
		"vmess://" + base64.StdEncoding.EncodeToString([]byte(vmessJSON)),
	}, "\n")
	up := filepath.Join(dir, "multi.txt")
	_ = os.WriteFile(up, []byte(uris), 0o600)
	uItems, _, err := parseSourceFile(up)
	if err != nil || len(uItems) != 3 {
		t.Fatalf("expected 3 multi-protocol URI items, got %d err=%v", len(uItems), err)
	}

	// 4. Unknown / non-standard text must fail cleanly so other plugins (e.g. private plugins) handle it.
	bad := filepath.Join(dir, "unknown.txt")
	_ = os.WriteFile(bad, []byte("not-a-proxy-uri\nrandom-text-line\n"), 0o600)
	if _, _, err := parseSourceFile(bad); err == nil {
		t.Fatalf("expected parse error for unknown text format")
	}
}
