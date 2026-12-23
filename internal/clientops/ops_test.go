package clientops

import "testing"

func TestSetGitGlobalProxyRejectsNonLoopback(t *testing.T) {
	bad := []string{
		"",
		"http://example.com:8080",
		"http://192.168.1.10:10809",
		"socks5://127.0.0.1:10808",
		"http://127.0.0.1",
		"http://127.0.0.1:0",
		"http://127.0.0.1:99999",
		"http://user:pass@127.0.0.1:10809",
		"http://127.0.0.1:10809/path",
		"http://127.0.0.1:10809?x=1",
		"not-a-url",
	}
	for _, raw := range bad {
		if err := SetGitGlobalProxy(true, raw); err == nil {
			t.Fatalf("expected error for non-loopback or invalid proxy %q, got nil", raw)
		}
	}
}

func TestValidateLoopbackHTTPProxy(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:10809",
		"http://localhost:7890",
		"http://[::1]:10809",
	}
	for _, raw := range valid {
		if _, err := validateLoopbackHTTPProxy(raw); err != nil {
			t.Fatalf("expected %q to be valid loopback proxy, got %v", raw, err)
		}
	}
}

func TestAcquireSingleInstanceDoubleLock(t *testing.T) {
	g1, ok1, err := AcquireSingleInstance()
	if err != nil {
		t.Fatalf("first AcquireSingleInstance error: %v", err)
	}
	if !ok1 || g1 == nil {
		t.Skip("another MCore instance is currently holding the live single-instance lock on this machine")
	}
	defer g1.Release()

	g2, ok2, err := AcquireSingleInstance()
	if err != nil {
		t.Fatalf("second AcquireSingleInstance error: %v", err)
	}
	if ok2 || g2 != nil {
		if g2 != nil {
			g2.Release()
		}
		t.Fatalf("expected second AcquireSingleInstance to return acquired=false while first holds lock")
	}
}
