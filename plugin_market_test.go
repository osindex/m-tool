package main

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
	"time"

	"github.com/egoist/mygo/ui"

	"mcore/internal/config"
	"mcore/internal/plugin"
	"mcore/internal/uiapp"
)

func buildTestPluginBundleZip(t *testing.T, files map[string]string) ([]byte, string) {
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

func TestPluginMarketPublicRepoAndDynamicBundleUI(t *testing.T) {
	goodZip, goodSHA := buildTestPluginBundleZip(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"pub-demo-panel","name":"公共仓演示插件","version":"1.1.0","author":"OpenSource","category":"社区扩展","description":"托管在公共仓库的动态工作台插件","entry_html":"web/index.html"}`,
		"web/index.html":     `<!doctype html><html><body><h1>MCore Public Repo Bundle</h1></body></html>`,
	})
	evilZip, evilSHA := buildTestPluginBundleZip(t, map[string]string{
		"../escape.txt":      "pwned",
		"plugin-bundle.json": `{"schema_version":1,"id":"evil-plugin","version":"1.0.0"}`,
		"web/index.html":     `<h1>bad</h1>`,
	})

	platKey := runtime.GOOS + "-" + runtime.GOARCH
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/market-catalog.json":
			cat := plugin.Catalog{
				SchemaVersion: 1,
				MarketName:    "Mock 公共插件仓库",
				Plugins: []plugin.Manifest{
					{
						ID:             "pub-demo-panel",
						Name:           "公共仓演示插件",
						Version:        "1.1.0",
						Author:         "OpenSource",
						Category:       "社区扩展",
						Description:    "托管在公共仓库的动态工作台插件",
						Runtime:        plugin.RuntimeBundle,
						Capabilities:   []string{"ui_panel"},
						WorkspaceEntry: true,
						Packages: map[string]plugin.PlatformPackage{
							platKey: {PackageURL: srv.URL + "/good.zip", SHA256: goodSHA},
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(cat)
		case "/good.zip":
			_, _ = w.Write(goodZip)
		case "/evil.zip":
			_, _ = w.Write(evilZip)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	ws := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.WorkspaceDir = ws
	cfg.APIKey = "sk-mcore-secret-never-leak"
	cfg.PluginCatalogURL = srv.URL + "/market-catalog.json"
	if err := config.Save(home, cfg); err != nil {
		t.Fatal(err)
	}

	app, err := uiapp.New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	// Verify Zip-Slip is rejected.
	if err := app.Plugins().InstallWithContext(context.Background(), plugin.Manifest{
		ID:         "evil-plugin",
		Name:       "Evil",
		Version:    "1.0.0",
		Runtime:    plugin.RuntimeBundle,
		PackageURL: srv.URL + "/evil.zip",
		SHA256:     evilSHA,
	}); err == nil {
		t.Fatal("expected Zip-Slip bundle install to fail")
	}

	// Open Plugin Market in headless MyGo UI and sync the mock public repo catalog.
	tt := ui.NewTester(app.View, 1360, 1400)
	if err := tt.Click("插件市场"); err != nil {
		t.Fatalf("click 插件市场: %v (texts=%q)", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("公共插件仓库源（无需登录，支持多个逗号分隔）") {
		t.Fatalf("expected market view rendered, got %q", tt.Texts())
	}

	if err := tt.Click("保存并同步"); err != nil {
		t.Fatalf("click 保存并同步: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("公共仓演示插件") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !tt.HasText("公共仓演示插件") {
		t.Fatalf("expected remote public repo plugin listed, got %q", tt.Texts())
	}

	// Install the public repo dynamic bundle plugin.
	var targetMan plugin.Manifest
	for _, p := range app.Plugins().Catalog().Plugins {
		if p.ID == "pub-demo-panel" {
			targetMan = p
			break
		}
	}
	if err := app.Plugins().InstallWithContext(context.Background(), targetMan); err != nil {
		t.Fatalf("install pub-demo-panel: %v", err)
	}
	app.RefreshPluginsUI()
	tt.Frame()

	// Ensure app plugins stay strictly isolated from proxy plugins dir (<home>/plugins).
	if _, err := os.Stat(filepath.Join(home, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("app plugin unexpectedly created proxy plugins dir")
	}

	// Click the dynamically mounted sidebar entry for the public repo bundle plugin.
	if err := tt.Click("◆ 公共仓演示插件"); err != nil {
		t.Fatalf("click dynamic plugin sidebar entry: %v (texts=%q)", err, tt.Texts())
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("公共仓演示插件 · 动态插件已就绪") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !tt.HasText("公共仓演示插件 · 动态插件已就绪") {
		t.Fatalf("expected bundle workspace ready banner, got %q", tt.Texts())
	}

	// Verify loopback host bridge security and non-leakage of APIKey.
	inst, err := app.Plugins().StartBundle(targetMan.ID)
	if err != nil {
		t.Fatalf("StartBundle: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, inst.Origin+"/host/info", nil)
	req.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /host/info: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), "sk-mcore-secret") {
		t.Fatalf("unexpected /host/info status=%d body=%s", resp.StatusCode, string(body))
	}

	// Install native-port plugin (工作区审计) and verify native Declarative UI rendering.
	if err := app.Plugins().Install(plugin.Manifest{
		ID:             "mcore-workspace-audit",
		Name:           "工作区审计",
		Version:        "1.0.0",
		Runtime:        plugin.RuntimeNativePort,
		Capabilities:   []string{"ui_panel"},
		WorkspaceEntry: true,
	}); err != nil {
		t.Fatalf("install native plugin: %v", err)
	}
	app.RefreshPluginsUI()
	tt.Frame()
	if err := tt.Click("◆ 工作区审计"); err != nil {
		t.Fatalf("click native plugin sidebar entry: %v", err)
	}
	tt.Frame()
	if !tt.HasText("文件类型分布 (Top 12)") {
		t.Fatalf("expected native workspace audit panel rendered, got %q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signals in plugin market/bundle UI: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects in plugin market/bundle UI: %v", se)
	}
}
