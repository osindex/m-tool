package climesh

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCoordinatorDaemonAuthDiscoveryAndMCPBridgeV2(t *testing.T) {
	home := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()

	daemon, err := StartCoordinatorDaemon(mgr)
	if err != nil {
		t.Fatalf("StartCoordinatorDaemon: %v", err)
	}
	defer daemon.Close()

	// 1. Unauthenticated / wrong token requests must be rejected with 401
	unauthResp, err := http.Get("http://" + daemon.Addr() + "/v1/health")
	if err != nil {
		t.Fatalf("unauth GET: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without token, got %d", unauthResp.StatusCode)
	}

	reqBad, _ := http.NewRequest(http.MethodGet, "http://"+daemon.Addr()+"/v1/health", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong-token")
	badResp, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatalf("wrong token GET: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", badResp.StatusCode)
	}

	// 2. DiscoverDaemon succeeds and verifies HMAC server identity proof
	dc := DiscoverDaemon(home)
	if dc == nil {
		t.Fatalf("expected DiscoverDaemon to discover live coordinator")
	}
	defer dc.Close()
	h, err := dc.Health(context.Background())
	if err != nil || !h.OK || h.ProtocolVersion != DaemonProtocolVer || h.Addr != daemon.Addr() {
		t.Fatalf("unexpected daemon health: %+v err=%v", h, err)
	}

	// 3. MCP cli_status routes through daemon-v2 automatically
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cli_status","arguments":{}}}` + "\n"
	var out bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeMCPStdio: %v", err)
	}
	if !strings.Contains(out.String(), "daemon-v2") {
		t.Fatalf("expected MCP cli_status to route through daemon-v2, got: %s", out.String())
	}

	// 4. Nested cycle guardrail MUST still enforce across CoordinatorDaemon via trusted hop headers!
	t.Setenv(EnvHop, "1")
	t.Setenv(EnvMaxHop, "2")
	t.Setenv(EnvChain, "codex->agy")
	t.Setenv(EnvCaller, "agy")
	cycleInput := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cli_run","arguments":{"agent":"codex","prompt":"loop back"}}}` + "\n"
	var cycleOut bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(cycleInput), &cycleOut); err != nil {
		t.Fatalf("ServeMCPStdio cycle: %v", err)
	}
	if !strings.Contains(cycleOut.String(), `"isError":true`) || !strings.Contains(cycleOut.String(), "循环") {
		t.Fatalf("expected daemon-v2 to reject codex->agy->codex cycle, got: %s", cycleOut.String())
	}

	// 5. Rogue server returning empty 200 on stale daemon.json port must be rejected by DiscoverDaemon
	rogue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer rogue.Close()
	staleHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(staleHome, "mesh"), 0o700)
	staleDesc, _ := json.Marshal(daemonDescriptor{
		ProtocolVersion: DaemonProtocolVer,
		Addr:            rogue.Listener.Addr().String(),
		Token:           "fake-token-1234",
		PID:             os.Getpid(),
	})
	_ = os.WriteFile(filepath.Join(staleHome, "mesh", daemonInfoFilename), staleDesc, 0o600)
	if got := DiscoverDaemon(staleHome); got != nil {
		got.Close()
		t.Fatalf("expected DiscoverDaemon to reject rogue server without valid HMAC proof")
	}

	// 6. Close removes daemon.json cleanly
	daemon.Close()
	if _, statErr := os.Stat(filepath.Join(home, "mesh", daemonInfoFilename)); !os.IsNotExist(statErr) {
		t.Fatalf("expected daemon.json removed on Close, statErr=%v", statErr)
	}
}

func TestLimiterConcurrencyNestedHopHeadroomAndQueueCancellation(t *testing.T) {
	home := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()

	mgr.SetLimiterConfig(LimiterConfig{
		MaxConcurrent:         2,
		MaxPerAgent:           1,
		MinDispatchIntervalMs: 0,
	})

	// Acquire first slot for claude (hop=1)
	if err := mgr.acquireExecutionSlot(context.Background(), "claude", 1, nil); err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	// Second concurrent acquire for same agent must queue & cancel cleanly on ctx cancel
	queuedCalled := make(chan struct{}, 1)
	cancelCtx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- mgr.acquireExecutionSlot(cancelCtx, "claude", 1, func() {
			queuedCalled <- struct{}{}
		})
	}()

	select {
	case <-queuedCalled:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected second same-agent acquire to enter queued state")
	}
	cancel()
	select {
	case err := <-doneCh:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled while queued, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("queued acquire did not abort promptly on cancel")
	}

	// Acquire 2nd top-level slot for codex (hop=1) -> global MaxConcurrent=2 now full
	if err := mgr.acquireExecutionSlot(context.Background(), "codex", 1, nil); err != nil {
		t.Fatalf("second top-level acquire: %v", err)
	}

	// Nested child hop (hop=2) on BOTH an idle agent (agy) AND a busy agent (codex) MUST acquire headroom without deadlocking!
	nestedCtx, nestedCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer nestedCancel()
	if err := mgr.acquireExecutionSlot(nestedCtx, "agy", 2, nil); err != nil {
		t.Fatalf("expected nested hop=2 child (agy) to avoid global slot deadlock, got: %v", err)
	}
	if err := mgr.acquireExecutionSlot(nestedCtx, "codex", 2, nil); err != nil {
		t.Fatalf("expected nested hop=2 cross-delegation (claude->codex while codex busy) to avoid deadlock, got: %v", err)
	}
	mgr.releaseExecutionSlot("codex")
	mgr.releaseExecutionSlot("agy")
	mgr.releaseExecutionSlot("codex")
	mgr.releaseExecutionSlot("claude")

	if h := mgr.PoolHealth(); h.RunningTasks != 0 || h.QueuedTasks != 0 {
		t.Fatalf("expected 0 running/queued after release, got %+v", h)
	}
}

func TestWarmStreamJSONProtocolWaitDedupeAndSessionCache(t *testing.T) {
	raw, err := encodeStreamJSONUserTurn("hello mesh")
	if err != nil {
		t.Fatalf("encodeStreamJSONUserTurn: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj["type"] != "user" {
		t.Fatalf("unexpected encoded turn JSON: %s err=%v", string(raw), err)
	}

	// Claude terminal result event
	term, isErr, txt, cid := isTerminalStreamJSONResult(`{"type":"result","session_id":"sess-1","result":"done","is_error":false}`)
	if !term || isErr || txt != "done" || cid != "sess-1" {
		t.Fatalf("unexpected claude terminal parse: term=%v isErr=%v txt=%q cid=%q", term, isErr, txt, cid)
	}

	// Untyped Agy terminal error event
	term, isErr, txt, cid = isTerminalStreamJSONResult(`{"conversation_id":"conv-9","status":"ERROR","error":"quota"}`)
	if !term || !isErr || txt != "quota" || cid != "conv-9" {
		t.Fatalf("unexpected agy terminal parse: term=%v isErr=%v txt=%q cid=%q", term, isErr, txt, cid)
	}

	// Intermediate typed frame with status:"success" MUST NOT be treated as terminal (prevents stream desync!)
	if term, _, _, _ := isTerminalStreamJSONResult(`{"type":"tool_result","status":"success","result":"partial"}`); term {
		t.Fatalf("expected typed tool_result frame with status=success NOT to be terminal")
	}

	// Wait task ID deduplication & cap
	deduped, err := dedupeAndCapTaskIDs([]string{"mesh-111", "mesh-111", "mesh-222"})
	if err != nil || len(deduped) != 2 {
		t.Fatalf("expected 2 deduplicated IDs, got %v err=%v", deduped, err)
	}
	tooMany := make([]string, maxWaitTaskIDs+1)
	for i := range tooMany {
		tooMany[i] = "mesh-task-" + string(rune('a'+i))
	}
	if _, err := dedupeAndCapTaskIDs(tooMany); err == nil {
		t.Fatalf("expected dedupeAndCapTaskIDs to reject > %d unique IDs", maxWaitTaskIDs)
	}

	// Session continuity cache includes hop/chain isolation AND persists across restarts
	home := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()
	key1 := makeSessionBucketKey("claude", home, "review", "", true, 1, 2, "codex->claude")
	key2 := makeSessionBucketKey("claude", home, "review", "", true, 2, 2, "agy->codex->claude")
	mgr.storeSessionCache(key1, "sess-abc")
	if got := mgr.lookupSessionCache(key1); got != "sess-abc" {
		t.Fatalf("expected cached session sess-abc, got %q", got)
	}
	if got := mgr.lookupSessionCache(key2); got != "" {
		t.Fatalf("expected deeper hop bucket NOT to reuse shallower hop session, got %q", got)
	}

	// Verify disk persistence across Manager restart (sessions.json)
	mgrRestarted := NewManager(home, home)
	defer mgrRestarted.Close()
	if got := mgrRestarted.lookupSessionCache(key1); got != "sess-abc" {
		t.Fatalf("expected persisted session sess-abc after restart, got %q", got)
	}

	// Verify ResetWarmPool clears both memory and sessions.json on disk
	mgrRestarted.ResetWarmPool()
	if got := mgrRestarted.lookupSessionCache(key1); got != "" {
		t.Fatalf("expected session cache cleared after ResetWarmPool, got %q", got)
	}
	mgrAfterReset := NewManager(home, home)
	defer mgrAfterReset.Close()
	if got := mgrAfterReset.lookupSessionCache(key1); got != "" {
		t.Fatalf("expected persisted sessions.json cleared after ResetWarmPool, got %q", got)
	}
}

func TestSessionCacheLRUEvictionFlagSanitizationAndDefaultReuse(t *testing.T) {
	if warmWorkerIdleTTL != 30*time.Minute || maxWarmPoolWorkers != 4 {
		t.Fatalf("expected 30m idle TTL & 4 warm workers, got ttl=%v max=%d", warmWorkerIdleTTL, maxWarmPoolWorkers)
	}

	// 1. effectiveReuseSession defaults to true for non-worktree MCP calls and honors explicit false
	f := false
	tr := true
	if !effectiveReuseSession(nil, false) {
		t.Fatalf("expected omitted reuse_session to default true for non-worktree")
	}
	if effectiveReuseSession(nil, true) {
		t.Fatalf("expected omitted reuse_session to default false for worktree")
	}
	if effectiveReuseSession(&f, false) {
		t.Fatalf("expected explicit reuse_session=false to be respected")
	}
	if effectiveReuseSession(&tr, true) {
		t.Fatalf("expected worktree=true to disable session reuse")
	}

	// 2. True LRU eviction preserves hot entries when exceeding maxCachedSessions
	home := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()

	baseTime := time.Now().Add(-2 * time.Hour)
	hotKey := makeSessionBucketKey("claude", home, "hot-bucket", "", true, 1, 2, "codex->claude")
	coldKey := makeSessionBucketKey("claude", home, "cold-bucket-0", "", true, 1, 2, "codex->claude")

	mgr.mu.Lock()
	mgr.sessionCache[coldKey] = cachedSessionEntry{ConversationID: "sess-cold-0", LastUsed: baseTime}
	mgr.sessionCache[hotKey] = cachedSessionEntry{ConversationID: "sess-hot", LastUsed: baseTime.Add(time.Minute)}
	for i := 1; i < maxCachedSessions-1; i++ {
		k := makeSessionBucketKey("codex", home, "bucket-"+string(rune('a'+(i%26)))+string(rune('0'+(i/26))), "", true, 1, 2, "agy->codex")
		mgr.sessionCache[k] = cachedSessionEntry{ConversationID: "sess-fill", LastUsed: baseTime.Add(time.Duration(i+2) * time.Minute)}
	}
	mgr.mu.Unlock()

	// Touch hotKey so its LastUsed becomes now; then store a brand-new key to trigger eviction of coldKey only.
	if got := mgr.lookupSessionCache(hotKey); got != "sess-hot" {
		t.Fatalf("expected hotKey lookup to return sess-hot, got %q", got)
	}
	newKey := makeSessionBucketKey("agy", home, "newest", "", true, 1, 2, "claude->agy")
	mgr.storeSessionCache(newKey, "sess-newest")

	if got := mgr.lookupSessionCache(hotKey); got != "sess-hot" {
		t.Fatalf("expected hotKey to survive LRU eviction, got %q", got)
	}
	if got := mgr.lookupSessionCache(newKey); got != "sess-newest" {
		t.Fatalf("expected newKey to be stored, got %q", got)
	}
	if got := mgr.lookupSessionCache(coldKey); got != "" {
		t.Fatalf("expected oldest coldKey to be evicted by LRU, still got %q", got)
	}

	// 3. Tampered sessions.json containing flag-like conversation_id or expired record is safely ignored on load
	badHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badHome, "mesh"), 0o700)
	badRecs := []persistedSessionRecord{
		{
			Agent: "claude", Cwd: badHome, SessionKey: "bad", AutoApprove: true,
			NextHop: 1, MaxHop: 2, NextChain: "codex->claude",
			ConversationID: "--evil-flag", LastUsedUnix: time.Now().Unix(),
		},
		{
			Agent: "claude", Cwd: badHome, SessionKey: "expired", AutoApprove: true,
			NextHop: 1, MaxHop: 2, NextChain: "codex->claude",
			ConversationID: "sess-expired", LastUsedUnix: time.Now().Add(-10 * 24 * time.Hour).Unix(),
		},
		{
			Agent: "claude", Cwd: badHome, SessionKey: "good", AutoApprove: true,
			NextHop: 1, MaxHop: 2, NextChain: "codex->claude",
			ConversationID: "sess-valid-1", LastUsedUnix: time.Now().Add(365 * 24 * time.Hour).Unix(), // future timestamp must be clamped to now
		},
	}
	raw, _ := json.Marshal(badRecs)
	_ = os.WriteFile(filepath.Join(badHome, "mesh", sessionCacheFile), raw, 0o600)
	mgrBad := NewManager(badHome, badHome)
	defer mgrBad.Close()
	if h := mgrBad.PoolHealth(); h.CachedSessions != 1 {
		t.Fatalf("expected only 1 valid non-expired session loaded, got %d", h.CachedSessions)
	}
	goodKey := makeSessionBucketKey("claude", badHome, "good", "", true, 1, 2, "codex->claude")
	mgrBad.mu.Lock()
	clampedTS := mgrBad.sessionCache[goodKey].LastUsed
	mgrBad.mu.Unlock()
	if clampedTS.After(time.Now().Add(5 * time.Second)) {
		t.Fatalf("expected future timestamp in sessions.json to be clamped to now, got %v", clampedTS)
	}
	if got := mgrBad.lookupSessionCache(goodKey); got != "sess-valid-1" {
		t.Fatalf("expected valid session sess-valid-1 loaded, got %q", got)
	}
	// Compare-and-delete must NOT evict when expectedConvID mismatches a newer session ID
	mgrBad.evictSessionCache(goodKey, "sess-older-mismatch")
	if got := mgrBad.lookupSessionCache(goodKey); got != "sess-valid-1" {
		t.Fatalf("expected mismatched evictSessionCache NOT to evict newer session, got %q", got)
	}
	mgrBad.evictSessionCache(goodKey, "sess-valid-1")
	if got := mgrBad.lookupSessionCache(goodKey); got != "" {
		t.Fatalf("expected matching evictSessionCache to clear goodKey, got %q", got)
	}
}
