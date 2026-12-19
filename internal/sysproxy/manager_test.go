package sysproxy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type fakeBackend struct {
	cur     string
	history []string
}

func (f *fakeBackend) Snapshot() (json.RawMessage, error) {
	return json.Marshal(map[string]string{"state": f.cur})
}

func (f *fakeBackend) Enable(addr string) error {
	f.cur = "global:" + addr
	f.history = append(f.history, f.cur)
	return nil
}

func (f *fakeBackend) EnablePAC(u string) error {
	f.cur = "pac:" + u
	f.history = append(f.history, f.cur)
	return nil
}

func (f *fakeBackend) Restore(raw json.RawMessage) error {
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	f.cur = m["state"]
	f.history = append(f.history, "restore:"+f.cur)
	return nil
}

func TestManagerLiveModeSwitchPreservesOriginalSnapshot(t *testing.T) {
	fb := &fakeBackend{cur: "direct-original"}
	snapPath := filepath.Join(t.TempDir(), "system-proxy.json")
	mgr := &Manager{path: snapPath, backend: fb}

	if err := mgr.Enable("127.0.0.1:10809"); err != nil {
		t.Fatalf("Enable global failed: %v", err)
	}
	if fb.cur != "global:127.0.0.1:10809" {
		t.Fatalf("expected global proxy active, got %q", fb.cur)
	}

	// Switch Global -> PAC in-place without losing original backup snapshot
	if err := mgr.EnablePAC("http://127.0.0.1:10810/proxy.pac"); err != nil {
		t.Fatalf("EnablePAC live switch failed: %v", err)
	}
	if fb.cur != "pac:http://127.0.0.1:10810/proxy.pac" {
		t.Fatalf("expected PAC proxy active after live switch, got %q", fb.cur)
	}

	// Switch PAC -> Global in-place
	if err := mgr.Enable("127.0.0.1:10809"); err != nil {
		t.Fatalf("Enable global live switch failed: %v", err)
	}
	if fb.cur != "global:127.0.0.1:10809" {
		t.Fatalf("expected global proxy active again, got %q", fb.cur)
	}

	// Simulate fresh manager after crash with leftover system-proxy.json -> should adopt & switch cleanly!
	mgrAfterCrash := &Manager{path: snapPath, backend: fb}
	if err := mgrAfterCrash.EnablePAC("http://127.0.0.1:10810/proxy.pac"); err != nil {
		t.Fatalf("EnablePAC after leftover snapshot failed: %v", err)
	}
	if fb.cur != "pac:http://127.0.0.1:10810/proxy.pac" {
		t.Fatalf("expected PAC after crash recovery, got %q", fb.cur)
	}

	// Restore must return to the ORIGINAL pre-MCore state ("direct-original"), never an intermediate mode!
	if err := mgrAfterCrash.Restore(); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if fb.cur != "direct-original" {
		t.Fatalf("expected restored original state 'direct-original', got %q (history=%v)", fb.cur, fb.history)
	}
}

type failingBackend struct {
	fakeBackend
	failEnable bool
}

func (f *failingBackend) Enable(addr string) error {
	if f.failEnable {
		return os.ErrPermission
	}
	return f.fakeBackend.Enable(addr)
}

func TestManagerRejectsCorruptSnapshotAndHandlesEnableFailure(t *testing.T) {
	// 1. Corrupt / 0-byte leftover snapshot MUST be rejected instead of allowing unrestorable changes
	for _, bad := range [][]byte{{}, []byte("{truncated")} {
		fb := &fakeBackend{cur: "orig"}
		p := filepath.Join(t.TempDir(), "system-proxy.json")
		if err := os.WriteFile(p, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		mgr := &Manager{path: p, backend: fb}
		if err := mgr.Enable("127.0.0.1:10809"); err == nil {
			t.Fatalf("expected error for corrupt/empty snapshot %q", string(bad))
		}
		if fb.cur != "orig" {
			t.Fatalf("OS proxy should remain untouched on corrupt snapshot, got %q", fb.cur)
		}
	}

	// 2. Live switch enable failure returns error and preserves original snapshot
	fb := &failingBackend{fakeBackend: fakeBackend{cur: "orig"}}
	p := filepath.Join(t.TempDir(), "system-proxy.json")
	mgr := &Manager{path: p, backend: fb}
	if err := mgr.EnablePAC("http://127.0.0.1:10810/proxy.pac"); err != nil {
		t.Fatalf("initial EnablePAC failed: %v", err)
	}
	fb.failEnable = true
	if err := mgr.Enable("127.0.0.1:10809"); err == nil {
		t.Fatalf("expected Enable failure during live switch")
	}
	if err := mgr.Restore(); err != nil {
		t.Fatalf("Restore after failed live switch failed: %v", err)
	}
	if fb.cur != "orig" {
		t.Fatalf("expected original state 'orig' restored, got %q", fb.cur)
	}
}
