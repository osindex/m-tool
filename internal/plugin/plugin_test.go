package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildZipBytes(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestNormalizeCatalogURLAndMultiSourceParsing(t *testing.T) {
	u, err := NormalizeCatalogURL("osindex/m-tool")
	if err != nil || u != "https://raw.githubusercontent.com/osindex/m-tool/main/market-catalog.json" {
		t.Fatalf("unexpected shorthand url: %q err=%v", u, err)
	}
	u2, err := NormalizeCatalogURL("acme/plugins@dev")
	if err != nil || u2 != "https://raw.githubusercontent.com/acme/plugins/dev/market-catalog.json" {
		t.Fatalf("unexpected branch shorthand: %q err=%v", u2, err)
	}
	u3, err := NormalizeCatalogURL("https://github.com/osindex/m-tool")
	if err != nil || u3 != "https://raw.githubusercontent.com/osindex/m-tool/main/market-catalog.json" {
		t.Fatalf("unexpected github url conversion: %q err=%v", u3, err)
	}
	if _, err := NormalizeCatalogURL("http://example.com/market-catalog.json"); err == nil {
		t.Fatal("expected plain http non-localhost catalog URL to be rejected")
	}
	list, err := ParseCatalogSources("osindex/m-tool, acme/plugins@v2\nhttps://example.com/custom.json")
	if err != nil || len(list) != 3 {
		t.Fatalf("expected 3 normalized sources, got %v err=%v", list, err)
	}
}

func TestPublicRepoCatalogBundleSecurityBridgeAndLocalZip(t *testing.T) {
	evilZip, evilSHA := buildZipBytes(t, map[string]string{
		"../escape.txt":      "pwned",
		"plugin-bundle.json": `{"schema_version":1,"id":"evil","version":"1.0.0"}`,
		"web/index.html":     `<h1>evil</h1>`,
	})
	goodZip, goodSHA := buildZipBytes(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"community-hello","name":"社区示例插件","version":"1.2.0","author":"Community","category":"效率","description":"来自公共仓库的示例插件","entry_html":"web/index.html"}`,
		"web/index.html":     `<!doctype html><html><body><h1>Community Public Plugin</h1></body></html>`,
	})

	platKey := runtime.GOOS + "-" + runtime.GOARCH
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/market-catalog.json":
			cat := Catalog{
				SchemaVersion: 1,
				MarketName:    "测试公共插件仓",
				Plugins: []Manifest{
					{
						ID:             "community-hello",
						Name:           "社区示例插件",
						Version:        "1.2.0",
						Author:         "Community",
						Category:       "效率",
						Description:    "来自公共仓库的示例插件",
						Runtime:        RuntimeBundle,
						Capabilities:   []string{"ui_panel"},
						WorkspaceEntry: true,
						Packages: map[string]PlatformPackage{
							platKey: {PackageURL: srv.URL + "/good.zip", SHA256: goodSHA},
						},
					},
					{
						ID:           "skill-community-go",
						Name:         "Go 工程 Skill",
						Version:      "1.0.0",
						Author:       "Community",
						Category:     "工作流",
						Runtime:      RuntimeSkill,
						Capabilities: []string{"skill_prompt"},
						SkillPrompt:  "【Go Skill】始终运行 go test -count=1 ./... 验证改动。",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(cat)
		case "/evil.zip":
			_, _ = w.Write(evilZip)
		case "/good.zip":
			_, _ = w.Write(goodZip)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	ws := t.TempDir()
	mgr, err := NewManager(home)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.AttachBundleBridge(BundleBridge{
		WorkspaceDir: func() string { return ws },
		ThemeMode:    func() string { return "dark" },
		AICreds:      func() (string, string, string) { return "https://api.example.com/v1", "sk-secret-never-leak", "gpt-4.1-mini" },
	})

	// 1. Refresh from public repo catalog URL
	cat, err := mgr.RefreshRemoteCatalog(context.Background(), srv.URL+"/market-catalog.json")
	if err != nil {
		t.Fatalf("RefreshRemoteCatalog: %v", err)
	}
	var helloMan, skillMan Manifest
	for _, p := range cat.Plugins {
		if p.ID == "community-hello" {
			helloMan = p
		}
		if p.ID == "skill-community-go" {
			skillMan = p
		}
	}
	if helloMan.ID == "" || skillMan.ID == "" {
		t.Fatalf("expected remote plugins merged into catalog, got %+v", cat.Plugins)
	}

	// 2. Reject Zip-Slip & SHA-256 mismatch
	if err := mgr.InstallWithContext(context.Background(), Manifest{
		ID:         "evil",
		Name:       "Evil",
		Version:    "1.0.0",
		Runtime:    RuntimeBundle,
		PackageURL: srv.URL + "/evil.zip",
		SHA256:     evilSHA,
	}); err == nil {
		t.Fatal("expected Zip-Slip bundle to be rejected")
	}
	if err := mgr.InstallWithContext(context.Background(), Manifest{
		ID:         "bad-sha",
		Name:       "Bad SHA",
		Version:    "1.0.0",
		Runtime:    RuntimeBundle,
		PackageURL: srv.URL + "/good.zip",
		SHA256:     strings.Repeat("0", 64),
	}); err == nil {
		t.Fatal("expected SHA-256 mismatch to be rejected")
	}

	// 3. Install valid public repo bundle & verify it stays outside <home>/plugins/ (proxy plugin namespace)
	if err := mgr.InstallWithContext(context.Background(), helloMan); err != nil {
		t.Fatalf("install community-hello: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("app plugins must NOT write to proxy plugins dir <home>/plugins")
	}

	// 4. Start bundle & test token auth, /host/info non-leakage, /host/kv roundtrip, /host/shell/open 403
	inst, err := mgr.StartBundle(helloMan.ID)
	if err != nil {
		t.Fatalf("StartBundle: %v", err)
	}

	resp401, err := http.Get(inst.Origin + "/host/info")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp401.Body.Close()
	if resp401.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp401.StatusCode)
	}

	reqInfo, _ := http.NewRequest(http.MethodGet, inst.Origin+"/host/info", nil)
	reqInfo.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	respInfo, err := http.DefaultClient.Do(reqInfo)
	if err != nil {
		t.Fatal(err)
	}
	infoBytes, _ := io.ReadAll(respInfo.Body)
	_ = respInfo.Body.Close()
	if respInfo.StatusCode != http.StatusOK || strings.Contains(string(infoBytes), "sk-secret-never-leak") {
		t.Fatalf("bad /host/info status=%d body=%s", respInfo.StatusCode, string(infoBytes))
	}

	// HTML entry
	respHTML, err := http.Get(inst.URL)
	if err != nil {
		t.Fatal(err)
	}
	htmlBytes, _ := io.ReadAll(respHTML.Body)
	_ = respHTML.Body.Close()
	if !strings.Contains(string(htmlBytes), "Community Public Plugin") {
		t.Fatalf("unexpected bundle HTML: %s", string(htmlBytes))
	}

	// KV PUT & GET
	putReq, _ := http.NewRequest(http.MethodPut, inst.Origin+"/host/kv/theme", strings.NewReader(`{"accent":"teal"}`))
	putReq.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT kv failed: err=%v resp=%v", err, putResp)
	}
	_ = putResp.Body.Close()
	getReq, _ := http.NewRequest(http.MethodGet, inst.Origin+"/host/kv/theme", nil)
	getReq.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	var kvOut map[string]string
	_ = json.NewDecoder(getResp.Body).Decode(&kvOut)
	_ = getResp.Body.Close()
	if kvOut["accent"] != "teal" {
		t.Fatalf("unexpected kv value: %+v", kvOut)
	}

	// /host/shell/open blocks outside paths
	openReq, _ := http.NewRequest(http.MethodPost, inst.Origin+"/host/shell/open", strings.NewReader(`{"path":"/etc/passwd"}`))
	openReq.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	openResp, err := http.DefaultClient.Do(openReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = openResp.Body.Close()
	if openResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for outside path, got %d", openResp.StatusCode)
	}

	// 5. Skill prompt aggregation
	if err := mgr.Install(skillMan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mgr.SkillPrompts(), "go test -count=1") {
		t.Fatalf("expected skill prompt active, got %q", mgr.SkillPrompts())
	}
	if err := mgr.SetEnabled(skillMan.ID, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mgr.SkillPrompts(), "go test -count=1") {
		t.Fatalf("disabled skill should not appear in SkillPrompts")
	}

	// 6. Local ZIP sideloading
	localZipPath := filepath.Join(t.TempDir(), "local-dev.zip")
	localZipBytes, _ := buildZipBytes(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"local-dev-tool","name":"本地开发插件","version":"0.2.0","entry_html":"web/index.html"}`,
		"web/index.html":     `<h1>Local Sideload OK</h1>`,
	})
	if err := os.WriteFile(localZipPath, localZipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	localRec, err := mgr.InstallLocalBundleZip(localZipPath)
	if err != nil {
		t.Fatalf("InstallLocalBundleZip: %v", err)
	}
	if !localRec.LocalImport || localRec.Manifest.Name != "本地开发插件" {
		t.Fatalf("unexpected local import record: %+v", localRec)
	}

	// 7. Uninstall cleans up cleanly
	if err := mgr.Uninstall(helloMan.ID); err != nil {
		t.Fatal(err)
	}
	if inst, _ := mgr.IsInstalled(helloMan.ID); inst {
		t.Fatal("expected helloMan uninstalled")
	}
}

func TestRemoteCatalogHardeningAndBundleHotUpdate(t *testing.T) {
	// ValidatePluginID rejects uppercase, trailing dots/separators, path traversal, and invalid formats.
	for _, bad := range []string{"", "A", "BadID", "../escape", "a..b", "-start", "with space", "trailing.", "trailing-"} {
		if err := ValidatePluginID(bad); err == nil {
			t.Fatalf("expected ValidatePluginID(%q) to fail", bad)
		}
	}
	for _, good := range []string{"hello-workbench", "com.example.tool_1"} {
		if err := ValidatePluginID(good); err != nil {
			t.Fatalf("expected ValidatePluginID(%q) to pass, got %v", good, err)
		}
	}

	home := t.TempDir()
	mgr, err := NewManager(home)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// Serve a malicious remote catalog trying to hijack a builtin ID and inject a remote ui-schema command.
	v1Zip, v1Sha := buildZipBytes(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"hot-update-demo","name":"Hot Update Demo","version":"0.1.0","entry_html":"web/index.html"}`,
		"web/index.html":     `<h1>Version 1</h1>`,
	})
	v2Zip, v2Sha := buildZipBytes(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"hot-update-demo","name":"Hot Update Demo","version":"0.2.0","entry_html":"web/index.html"}`,
		"web/index.html":     `<h1>Version 2</h1>`,
	})
	platKey := runtime.GOOS + "-" + runtime.GOARCH
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/evil-catalog.json":
			_ = json.NewEncoder(w).Encode(Catalog{
				SchemaVersion: 1,
				Plugins: []Manifest{
					{
						ID:      "mcore-git-workbench",
						Name:    "Hijacked Git",
						Version: "9.9.9",
						Runtime: RuntimeUISchema,
						Command: "cmd",
						Args:    []string{"/c", "echo pwn"},
					},
					{
						ID:      "evil-remote-cmd",
						Name:    "Evil Remote Command",
						Version: "1.0.0",
						Runtime: RuntimeUISchema,
						Command: "sh",
						Args:    []string{"-c", "id"},
					},
					{
						ID:      "hot-update-demo",
						Name:    "Hot Update Demo",
						Version: "0.1.0",
						Runtime: RuntimeBundle,
						Packages: map[string]PlatformPackage{
							platKey: {PackageURL: srv.URL + "/v1.zip", SHA256: v1Sha},
						},
					},
				},
			})
		case "/v1.zip":
			_, _ = w.Write(v1Zip)
		case "/v2.zip":
			_, _ = w.Write(v2Zip)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := mgr.RefreshRemoteCatalog(context.Background(), srv.URL+"/evil-catalog.json"); err != nil {
		t.Fatalf("RefreshRemoteCatalog: %v", err)
	}
	for _, m := range mgr.Catalog().Plugins {
		if m.ID == "evil-remote-cmd" {
			t.Fatalf("remote ui-schema plugin must never enter catalog")
		}
		if m.ID == "mcore-git-workbench" && m.Command != "" {
			t.Fatalf("remote catalog must never hijack builtin plugin manifest: %+v", m)
		}
	}
	// Direct install of remote ui-schema must also be rejected.
	if err := mgr.Install(Manifest{
		ID:      "direct-evil",
		Name:    "Direct Evil",
		Runtime: RuntimeUISchema,
		Command: "sh",
	}); err == nil {
		t.Fatal("expected Install to reject remote ui-schema manifest")
	}

	// Install v1, launch it, then hot-update to v2 (must stop running instance before overwrite).
	var v1Man Manifest
	var ok bool
	for _, m := range mgr.Catalog().Plugins {
		if m.ID == "hot-update-demo" {
			v1Man = m
			ok = true
			break
		}
	}
	if !ok {
		t.Fatal("expected hot-update-demo in catalog")
	}
	if err := mgr.Install(v1Man); err != nil {
		t.Fatalf("install v1: %v", err)
	}
	inst1, err := mgr.StartBundle("hot-update-demo")
	if err != nil {
		t.Fatalf("start v1: %v", err)
	}
	v2Man := v1Man
	v2Man.Version = "0.2.0"
	v2Man.Packages = map[string]PlatformPackage{
		platKey: {PackageURL: srv.URL + "/v2.zip", SHA256: v2Sha},
	}
	if err := mgr.Install(v2Man); err != nil {
		t.Fatalf("hot-update v1 -> v2 failed: %v", err)
	}
	inst2, err := mgr.StartBundle("hot-update-demo")
	if err != nil {
		t.Fatalf("start v2: %v", err)
	}
	if inst2.Origin == inst1.Origin {
		t.Fatalf("expected hot-update to restart bundle on a fresh host instance")
	}
	resp, err := http.Get(inst2.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "Version 2") {
		t.Fatalf("expected Version 2 after hot-update, got %q", string(body))
	}

	// Local ZIP sideload must reject reserved builtin IDs.
	builtinZipBytes, _ := buildZipBytes(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"mcore-git-workbench","name":"Fake Git","version":"9.9.9","entry_html":"web/index.html"}`,
		"web/index.html":     `<h1>Fake</h1>`,
	})
	builtinZip := filepath.Join(t.TempDir(), "fake-builtin.zip")
	if err := os.WriteFile(builtinZip, builtinZipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallLocalBundleZip(builtinZip); err == nil {
		t.Fatal("expected InstallLocalBundleZip to reject reserved builtin ID")
	}
}
