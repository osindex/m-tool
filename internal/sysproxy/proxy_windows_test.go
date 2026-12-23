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

func TestBuildWindowsBypassListSanitization(t *testing.T) {
	got := buildWindowsBypassList([]string{
		"*.example.com.",
		"*.cn",
		"203.0.113.10",
		"2001:db8::1",
		"-flag.bad.com",
		"bad\x00nul.com",
		"*",
		"a;b",
	})
	want := "localhost;127.*;[::1];<local>;example.com;*.example.com;cn;*.cn;203.0.113.10;[2001:db8::1]"
	if got != want {
		t.Fatalf("buildWindowsBypassList mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestSanitizeSavedSnapshotDropsInactiveHistoricalProxyVars(t *testing.T) {
	// Real-world dirty snapshot where proxy was OFF (Flags=1) but Windows retained old Clash/PAC strings.
	dirty := winSnapshot{
		Flags:   winFlagDirect,
		Server:  "127.0.0.1:7897",
		Bypass:  "localhost;127.*;<local>",
		AutoURL: "http://127.0.0.1:12899/proxy.pac",
	}
	clean := sanitizeSavedSnapshot(dirty)
	if clean.Flags != winFlagDirect || clean.Server != "" || clean.Bypass != "" || clean.AutoURL != "" {
		t.Fatalf("expected inactive strings stripped on restore, got %+v", clean)
	}

	// Self-polluted MCore PAC snapshot must also be stripped on save/restore.
	polluted := winSnapshot{
		Flags:   winFlagDirect | winFlagAutoProxyURL,
		AutoURL: "http://127.0.0.1:10810/proxy.pac?v=5",
	}
	cleanPolluted := sanitizeSavedSnapshot(polluted)
	if cleanPolluted.Flags != winFlagDirect || cleanPolluted.AutoURL != "" {
		t.Fatalf("expected MCore self PAC stripped from saved snapshot, got %+v", cleanPolluted)
	}

	// Intentional EnablePAC via normalizeApplySnapshot MUST keep MCore's PAC URL.
	enabling := normalizeApplySnapshot(polluted)
	if enabling.Flags != (winFlagDirect|winFlagAutoProxyURL) || enabling.AutoURL != polluted.AutoURL {
		t.Fatalf("expected normalizeApplySnapshot to preserve active EnablePAC, got %+v", enabling)
	}
}

func TestComputeForeignSafeRestorePreservesOtherProxyApps(t *testing.T) {
	savedDirect := winSnapshot{Flags: winFlagDirect}

	// Case 1: Clash Verge took over system proxy cleanly -> do NOT overwrite it.
	curForeignOnly := winSnapshot{
		Flags:  winFlagDirect | winFlagProxy,
		Server: "127.0.0.1:7897",
		Bypass: "localhost;<local>",
	}
	if _, shouldApply := computeForeignSafeRestore(curForeignOnly, savedDirect, "", "http://127.0.0.1:10810/proxy.pac?v=5"); shouldApply {
		t.Fatalf("expected Restore to skip overwriting active foreign proxy app")
	}

	// Case 2: Clash Verge enabled ProxyServer while MCore's PAC URL was still set -> clear ONLY MCore's PAC, keep Clash Verge!
	curMixed := winSnapshot{
		Flags:   winFlagDirect | winFlagProxy | winFlagAutoProxyURL,
		Server:  "127.0.0.1:7897",
		Bypass:  "localhost;<local>",
		AutoURL: "http://127.0.0.1:10810/proxy.pac?v=5",
	}
	next, shouldApply := computeForeignSafeRestore(curMixed, savedDirect, "", "http://127.0.0.1:10810/proxy.pac?v=5")
	if !shouldApply {
		t.Fatalf("expected Restore to strip leftover MCore PAC in mixed state")
	}
	if next.Flags != (winFlagDirect|winFlagProxy) || next.Server != "127.0.0.1:7897" || next.AutoURL != "" {
		t.Fatalf("expected Clash Verge preserved and MCore PAC cleared, got %+v", next)
	}

	// Case 3: Only MCore's PAC is active -> restore clean direct state (zero leftover vars).
	curMCore := winSnapshot{
		Flags:   winFlagDirect | winFlagAutoProxyURL,
		AutoURL: "http://127.0.0.1:10810/proxy.pac?v=5",
	}
	next, shouldApply = computeForeignSafeRestore(curMCore, savedDirect, "", "http://127.0.0.1:10810/proxy.pac?v=5")
	if !shouldApply || next.Flags != winFlagDirect || next.Server != "" || next.AutoURL != "" {
		t.Fatalf("expected clean direct restore, shouldApply=%v next=%+v", shouldApply, next)
	}

	// Case 4: Exact host:port boundary check — 127.0.0.1:1080 must NOT match 127.0.0.1:10809.
	if matchesMCoreProxyServer("http=127.0.0.1:10809;https=127.0.0.1:10809", "127.0.0.1:1080") {
		t.Fatalf("expected 127.0.0.1:1080 NOT to match 127.0.0.1:10809")
	}
	if !matchesMCoreProxyServer("http=127.0.0.1:10809;https=127.0.0.1:10809", "127.0.0.1:10809") {
		t.Fatalf("expected 127.0.0.1:10809 to match")
	}
	// Exact PAC port boundary when appliedPAC is set: another local proxy app on :12899 must NOT be matched.
	if matchesMCorePAC("http://127.0.0.1:12899/proxy.pac", "http://127.0.0.1:10810/proxy.pac?v=5") {
		t.Fatalf("expected foreign PAC on :12899 NOT to match appliedPAC on :10810")
	}
	if !matchesMCorePAC("http://127.0.0.1:10810/proxy.pac?v=6", "http://127.0.0.1:10810/proxy.pac?v=5") {
		t.Fatalf("expected same PAC host:port:path with bumped ?v=6 to match")
	}
}
