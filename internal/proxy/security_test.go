package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSecurityHardening_PluginBinaryTraversalAndLoopbackProbe(t *testing.T) {
	// 1. resolvePluginBinary must reject absolute paths, UNC paths, and .. traversal
	dir := t.TempDir()
	for _, bad := range []string{"../evil.exe", `..\..\evil.exe`, `/bin/sh`, `C:\Windows\System32\cmd.exe`, `\\host\share\a.exe`} {
		if got := resolvePluginBinary(dir, PluginManifest{Binary: bad}); got != "" {
			t.Fatalf("expected resolvePluginBinary(%q) rejected, got %q", bad, got)
		}
	}

	// Valid regular file strictly inside dir is accepted
	validBin := filepath.Join(dir, "plugin.exe")
	if err := os.WriteFile(validBin, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolvePluginBinary(dir, PluginManifest{Binary: "plugin.exe"}); got == "" {
		t.Fatalf("expected valid plugin inside dir to be accepted")
	}

	// 2. pluginDirsFor must NOT include untrusted current working directory
	cwd, err := os.Getwd()
	if err == nil {
		untrusted := filepath.Clean(filepath.Join(cwd, "plugins"))
		for _, d := range pluginDirsFor(t.TempDir(), t.TempDir(), "") {
			if filepath.Clean(d) == untrusted {
				t.Fatalf("pluginDirsFor must not load untrusted cwd plugins dir: %q", d)
			}
		}
	}

	// 3. ProbeActiveHTTPProxy rejects non-loopback addresses and non-2xx responses
	if _, _, err := ProbeActiveHTTPProxy(context.Background(), "192.168.1.5:8080", "http://example.com"); err == nil {
		t.Fatalf("expected non-loopback proxy address to be rejected")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	if _, _, err := ProbeActiveHTTPProxy(context.Background(), srv.Listener.Addr().String(), srv.URL); err == nil {
		t.Fatalf("expected HTTP 502 from proxy probe to fail")
	}
}
