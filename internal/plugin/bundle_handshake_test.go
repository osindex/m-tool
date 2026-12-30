package plugin

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSidecarHandshakeAndPinnedTLSHealthz(t *testing.T) {
	token := "test-mcore-sidecar-secret-token"
	doneCh := make(chan struct{})

	goodSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MCORE-Sidecar-Token") != "" {
			t.Errorf("host must not send X-MCORE-Sidecar-Token during unverified /healthz")
		}
		nonce := r.URL.Query().Get("nonce")
		w.Header().Set("X-MCORE-Sidecar-Proof", computeSidecarProof(token, "mcore-sidecar-health:"+nonce))
		w.WriteHeader(http.StatusOK)
	}))
	goodSrv.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	goodSrv.StartTLS()
	defer goodSrv.Close()

	leafSum := sha256.Sum256(goodSrv.Certificate().Raw)
	certHex := hex.EncodeToString(leafSum[:])
	addr := goodSrv.Listener.Addr().String()

	// 1. Valid stdout handshake (listen + cert_sha256 + HMAC proof) passes.
	validLine, _ := json.Marshal(map[string]string{
		"listen":      addr,
		"cert_sha256": certHex,
		"proof":       computeSidecarProof(token, "mcore-sidecar-ready:"+addr+":"+certHex),
	})
	gotHS, err := readSidecarHandshake(context.Background(), strings.NewReader(string(validLine)+"\n"), doneCh, token, time.Second)
	if err != nil || gotHS.addr != addr || hex.EncodeToString(gotHS.certSHA256) != certHex {
		t.Fatalf("expected valid handshake %q/%q, got hs=%+v err=%v", addr, certHex, gotHS, err)
	}

	// 2. Non-loopback listen rejected.
	badHostLine, _ := json.Marshal(map[string]string{
		"listen":      "192.168.1.10:43210",
		"cert_sha256": certHex,
		"proof":       computeSidecarProof(token, "mcore-sidecar-ready:192.168.1.10:43210:"+certHex),
	})
	if _, err := readSidecarHandshake(context.Background(), strings.NewReader(string(badHostLine)+"\n"), doneCh, token, time.Second); err == nil {
		t.Fatal("expected non-loopback sidecar handshake to fail")
	}

	// 3. Invalid HMAC proof rejected.
	badProofLine, _ := json.Marshal(map[string]string{
		"listen":      addr,
		"cert_sha256": certHex,
		"proof":       strings.Repeat("0", 64),
	})
	if _, err := readSidecarHandshake(context.Background(), strings.NewReader(string(badProofLine)+"\n"), doneCh, token, time.Second); err == nil {
		t.Fatal("expected invalid proof handshake to fail")
	}

	// 4. Challenge-response /healthz over pinned TLS 1.3 transport succeeds.
	pinnedTr := pinnedSidecarTransport(gotHS.certSHA256)
	defer pinnedTr.CloseIdleConnections()
	if err := waitForSidecarHealth(context.Background(), goodSrv.URL+"/healthz", token, pinnedTr, time.Second); err != nil {
		t.Fatalf("expected pinned TLS challenge-response /healthz to pass, got %v", err)
	}

	// 5. Wrong certificate fingerprint MUST fail TLS handshake (prevents port-reuse credential leak).
	wrongPin := make([]byte, sha256.Size)
	wrongTr := pinnedSidecarTransport(wrongPin)
	defer wrongTr.CloseIdleConnections()
	if err := waitForSidecarHealth(context.Background(), goodSrv.URL+"/healthz", token, wrongTr, 250*time.Millisecond); err == nil {
		t.Fatal("expected mismatched TLS cert pin to fail")
	}

	// 6. Redirecting /healthz MUST NOT be followed even with a valid TLS pin.
	redirSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, goodSrv.URL+"/healthz?nonce="+r.URL.Query().Get("nonce"), http.StatusFound)
	}))
	redirSrv.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	redirSrv.StartTLS()
	defer redirSrv.Close()
	redirSum := sha256.Sum256(redirSrv.Certificate().Raw)
	redirTr := pinnedSidecarTransport(redirSum[:])
	defer redirTr.CloseIdleConnections()
	if err := waitForSidecarHealth(context.Background(), redirSrv.URL+"/healthz", token, redirTr, 250*time.Millisecond); err == nil {
		t.Fatal("expected redirecting /healthz to be rejected without following redirect")
	}
}

func TestSafeSidecarEnvAndShellOpenHardening(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-never-leak-to-sidecar")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "ant-never-leak-to-sidecar")
	env := safeSidecarEnv("MCORE_PLUGIN_ID=demo")
	for _, kv := range env {
		if strings.HasPrefix(kv, "OPENAI_API_KEY=") || strings.HasPrefix(kv, "ANTHROPIC_AUTH_TOKEN=") {
			t.Fatalf("safeSidecarEnv leaked host secret: %s", kv)
		}
	}

	for _, blocked := range []string{"run.exe", "script.bat", "evil.ps1", "hack.sh", "payload.cmd", "Installer.pkg"} {
		if !isBlockedShellOpenExt(blocked) {
			t.Fatalf("expected %s to be blocked by isBlockedShellOpenExt", blocked)
		}
	}
	if isBlockedShellOpenExt("report.txt") || isBlockedShellOpenExt("data") {
		t.Fatal("expected plain text/dir to be allowed")
	}

	// Verify /host/shell/open blocks executable files even inside plugin data dir and blocks cross-origin requests.
	home := t.TempDir()
	mgr, err := NewManager(home)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	zipPath := filepath.Join(t.TempDir(), "hardened.zip")
	zipBytes, _ := buildZipBytes(t, map[string]string{
		"plugin-bundle.json": `{"schema_version":1,"id":"hardened-demo","version":"1.0.0","entry_html":"web/index.html"}`,
		"web/index.html":     `<h1>Hardened</h1>`,
	})
	if err := os.WriteFile(zipPath, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallLocalBundleZip(zipPath); err != nil {
		t.Fatal(err)
	}
	inst, err := mgr.StartBundle("hardened-demo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inst.URL, "#mcore_token=") || strings.Contains(inst.URL, "?mcore_token=") {
		t.Fatalf("expected fragment #mcore_token= URL (zero query token), got %q", inst.URL)
	}

	// Query token MUST NOT authorize /host/info (zero query token, header-only).
	qResp, err := http.Get(inst.Origin + "/host/info?mcore_token=" + inst.Token)
	if err != nil {
		t.Fatal(err)
	}
	_ = qResp.Body.Close()
	if qResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected query-param token rejected with 401, got %d", qResp.StatusCode)
	}

	// Cross-origin Origin header MUST be forbidden (403) even with valid token.
	xReq, _ := http.NewRequest(http.MethodGet, inst.Origin+"/host/info", nil)
	xReq.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	xReq.Header.Set("Origin", "https://evil.example.com")
	xResp, err := http.DefaultClient.Do(xReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = xResp.Body.Close()
	if xResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected cross-origin request rejected with 403, got %d", xResp.StatusCode)
	}

	// Executable inside dataDir MUST be rejected by /host/shell/open with 403.
	exeFile := filepath.Join(inst.DataDir, "evil.bat")
	if err := os.WriteFile(exeFile, []byte("@echo hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"path": exeFile})
	sReq, _ := http.NewRequest(http.MethodPost, inst.Origin+"/host/shell/open", strings.NewReader(string(body)))
	sReq.Header.Set("X-MCORE-Plugin-Token", inst.Token)
	sResp, err := http.DefaultClient.Do(sReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = sResp.Body.Close()
	if sResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected executable /host/shell/open rejected with 403, got %d", sResp.StatusCode)
	}
}
