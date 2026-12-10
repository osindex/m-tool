//go:build windows

package sysproxy

import (
	"encoding/json"
	"runtime"
	"testing"
	"unsafe"
)

func TestWindowsOptionLayoutAndSnapshot(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(option{}); got != 16 {
			t.Fatalf("expected sizeof(INTERNET_PER_CONN_OPTIONW)=16 on 64-bit, got %d", got)
		}
		if got := unsafe.Sizeof(optionList{}); got != 32 {
			t.Fatalf("expected sizeof(INTERNET_PER_CONN_OPTION_LISTW)=32 on 64-bit, got %d", got)
		}
	}

	raw, err := (winBackend{}).Snapshot()
	if err != nil {
		t.Fatalf("winBackend.Snapshot failed: %v", err)
	}
	var snap winSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	t.Logf("read Windows system proxy snapshot OK: flags=%d server=%q autoURL=%q", snap.Flags, snap.Server, snap.AutoURL)
}
