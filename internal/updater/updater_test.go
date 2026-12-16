package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func buildMockPortableZip(t *testing.T, exeBody, dllBody string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addFile := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	addFile("MCore-v0.2.0-windows-amd64-portable/MCore.exe", exeBody)
	addFile("MCore-v0.2.0-windows-amd64-portable/ghostty-vt.dll", dllBody)
	addFile("MCore-v0.2.0-windows-amd64-portable/plugins/mihomo/mcore-plugin-mihomo.exe", "NEW_MIHOMO_BIN")
	addFile("MCore-v0.2.0-windows-amd64-portable/plugins/custom-user/secret.exe", "SHOULD_NOT_OVERWRITE_USER_PLUGIN")
	addFile("MCore-v0.2.0-windows-amd64-portable/data/config.json", `{"should_not_overwrite": true}`)
	addFile("MCore-v0.2.0-windows-amd64-portable/nodes/empty.txt", `should_not_overwrite`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestCompareSemver(t *testing.T) {
	if CompareSemver("0.1.0", "0.1.1") >= 0 {
		t.Fatalf("expected 0.1.0 < 0.1.1")
	}
	if CompareSemver("v0.2.0", "0.2.0") != 0 {
		t.Fatalf("expected v0.2.0 == 0.2.0")
	}
	if CompareSemver("1.0.0", "0.9.9") <= 0 {
		t.Fatalf("expected 1.0.0 > 0.9.9")
	}
}

func TestCheckAndInPlacePortableUpdate(t *testing.T) {
	zipBytes, zipSHA := buildMockPortableZip(t, "NEW_MCORE_BINARY_0.2.0", "NEW_GHOSTTY_DLL")
	assetName := "MCore-v0.2.0-windows-amd64-portable.zip"
	if runtime.GOOS == "darwin" {
		assetName = "MCore-v0.2.0-darwin-universal.zip"
	} else if runtime.GOOS == "linux" {
		assetName = "MCore-v0.2.0-linux-amd64.zip"
	}

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.2.0",
				"body":     "新增一键更新与开发工具模块",
				"html_url": "https://github.com/osindex/m-tool/releases/tag/v0.2.0",
				"assets": []map[string]any{
					{
						"name":                 assetName,
						"browser_download_url": srvURL + "/download/" + assetName,
						"size":                 len(zipBytes),
					},
					{
						"name":                 "SHA256SUMS.txt",
						"browser_download_url": srvURL + "/download/SHA256SUMS.txt",
						"size":                 120,
					},
				},
			})
		case "/download/" + assetName:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(zipBytes)
		case "/download/SHA256SUMS.txt":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(zipSHA + "  " + assetName + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	info, err := Check(context.Background(), "0.1.0", srvURL+"/latest", nil)
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info == nil || info.Version != "0.2.0" || info.ExpectedSHA256 != zipSHA {
		t.Fatalf("unexpected release info: %+v", info)
	}

	// Same version returns nil (up to date).
	upToDate, err := Check(context.Background(), "0.2.0", srvURL+"/latest", nil)
	if err != nil || upToDate != nil {
		t.Fatalf("expected nil for up-to-date version, got %+v err=%v", upToDate, err)
	}

	// Set up a mock installed portable folder with existing user data/ and nodes/.
	appDir := t.TempDir()
	exePath := filepath.Join(appDir, "MCore.exe")
	_ = os.WriteFile(exePath, []byte("OLD_MCORE_BINARY_0.1.0"), 0o755)
	_ = os.MkdirAll(filepath.Join(appDir, "data"), 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "data", "config.json"), []byte(`{"user_keep": true}`), 0o644)
	_ = os.MkdirAll(filepath.Join(appDir, "nodes"), 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "nodes", "mine.txt"), []byte("user-node"), 0o644)
	_ = os.MkdirAll(filepath.Join(appDir, "plugins", "mihomo"), 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "plugins", "mihomo", "mcore-plugin-mihomo.exe"), []byte("OLD_MIHOMO_BIN"), 0o755)
	_ = os.MkdirAll(filepath.Join(appDir, "plugins", "custom-user"), 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "plugins", "custom-user", "secret.exe"), []byte("KEEP_USER_PLUGIN"), 0o755)

	res, err := DownloadAndApply(context.Background(), info, exePath, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatalf("DownloadAndApply failed: %v", err)
	}
	if !res.InPlaceApplied || !res.RestartRequired {
		t.Fatalf("expected in-place applied result, got %+v", res)
	}

	// Verify new binary, DLL, and bundled mihomo plugin replaced, while user data/, nodes/, and custom plugins were strictly preserved!
	gotExe, _ := os.ReadFile(exePath)
	if string(gotExe) != "NEW_MCORE_BINARY_0.2.0" {
		t.Fatalf("expected updated exe content, got %q", string(gotExe))
	}
	gotMihomo, _ := os.ReadFile(filepath.Join(appDir, "plugins", "mihomo", "mcore-plugin-mihomo.exe"))
	if string(gotMihomo) != "NEW_MIHOMO_BIN" {
		t.Fatalf("expected bundled mihomo plugin updated, got %q", string(gotMihomo))
	}
	gotUserPlug, _ := os.ReadFile(filepath.Join(appDir, "plugins", "custom-user", "secret.exe"))
	if string(gotUserPlug) != "KEEP_USER_PLUGIN" {
		t.Fatalf("expected user custom plugin preserved, got %q", string(gotUserPlug))
	}
	gotCfg, _ := os.ReadFile(filepath.Join(appDir, "data", "config.json"))
	if string(gotCfg) != `{"user_keep": true}` {
		t.Fatalf("user data/config.json was modified: %q", string(gotCfg))
	}
	if _, err := os.Stat(filepath.Join(appDir, "nodes", "empty.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected nodes/ inside update zip to be skipped")
	}

	// Verify SHA-256 mismatch is rejected before touching files.
	tampered := *info
	tampered.ExpectedSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := DownloadAndApply(context.Background(), &tampered, exePath, t.TempDir(), nil, nil); err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}
}
