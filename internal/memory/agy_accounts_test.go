package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcore/internal/clitools"
)

func TestAgy2TranscriptsShareMemoryAndExcerpt(t *testing.T) {
	home := t.TempDir()
	userHome := t.TempDir()
	ws := filepath.Join(userHome, "myproj")
	_ = os.MkdirAll(ws, 0o755)

	brainRoot := AgyBrainRoot(clitools.Agy2Home(home))
	logDir := filepath.Join(brainRoot, "agy2-conv-1", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := strings.Join([]string{
		`{"type":"USER_INPUT","workspace":` + mustJSON(ws) + `,"created_at":"2026-12-29T12:00:00Z","content":"排查 Wintun 驱动加载失败"}`,
		`{"type":"PLANNER_RESPONSE","workspace":` + mustJSON(ws) + `,"created_at":"2026-12-29T12:00:10Z","response":"原因是 wintun.dll 架构不匹配，换成 amd64 版本即可。"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(home, userHome)
	if st := eng.SyncAllLocal(context.Background()); st.UpdatedConvs != 1 {
		t.Fatalf("expected the agy2 conversation to be indexed, got %+v", st)
	}
	hits := eng.Search(SearchOptions{Query: "wintun.dll amd64", Workspace: ws, ForMCP: true})
	if len(hits) != 1 || hits[0].Source != SourceAgy {
		t.Fatalf("expected the agy2 conversation as an agy hit, got %+v", hits)
	}

	excerpt := AgyTranscriptExcerpt(brainRoot, "agy2-conv-1", 8, 6000)
	if !strings.HasPrefix(excerpt, "[用户] 排查 Wintun 驱动加载失败\n[助手] 原因是 wintun.dll") {
		t.Fatalf("unexpected excerpt: %q", excerpt)
	}
	if latest := AgyTranscriptExcerpt(brainRoot, "agy2-conv-1", 1, 6000); !strings.HasPrefix(latest, "[助手] ") || strings.Contains(latest, "[用户]") {
		t.Fatalf("maxTurns=1 should keep only the latest turn, got %q", latest)
	}
	for _, bad := range []string{"", "missing-conv", `..\agy2-conv-1`, "../agy2-conv-1", "agy2-conv-1/.."} {
		if got := AgyTranscriptExcerpt(brainRoot, bad, 8, 6000); got != "" {
			t.Fatalf("conversation id %q must yield no excerpt, got %q", bad, got)
		}
	}
}

func TestMultiAccountMemorySyncAndHooks(t *testing.T) {
	home := t.TempDir()
	userHome := t.TempDir()
	ws := filepath.Join(userHome, "workspace-multi")
	_ = os.MkdirAll(ws, 0o755)

	c2Home, err := clitools.InitAccountProfile(home, userHome, "claude2")
	if err != nil {
		t.Fatal(err)
	}
	x2Home, err := clitools.InitAccountProfile(home, userHome, "codex2")
	if err != nil {
		t.Fatal(err)
	}
	a3Home, err := clitools.InitAccountProfile(home, userHome, "agy3")
	if err != nil {
		t.Fatal(err)
	}

	// Write one transcript into each isolated profile (claude2, codex2, agy3).
	c2Proj := filepath.Join(c2Home, ".claude", "projects", "demo")
	_ = os.MkdirAll(c2Proj, 0o755)
	c2Lines := strings.Join([]string{
		`{"type":"user","cwd":` + mustJSON(ws) + `,"sessionId":"c2-sess","message":{"role":"user","content":"claude2 检查支付回调幂等性"}}`,
		`{"type":"assistant","cwd":` + mustJSON(ws) + `,"sessionId":"c2-sess","message":{"role":"assistant","content":[{"type":"text","text":"claude2 已确认使用唯一订单号防重放"}]}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(c2Proj, "c2-sess.jsonl"), []byte(c2Lines), 0o600)

	x2Sess := filepath.Join(x2Home, ".codex", "sessions", "2026", "12", "29")
	_ = os.MkdirAll(x2Sess, 0o755)
	x2Lines := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"x2-sess","cwd":` + mustJSON(ws) + `}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"codex2 优化 SQLite 索引查询"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"codex2 已添加复合索引 idx_orders_created"}]}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(x2Sess, "rollout-x2.jsonl"), []byte(x2Lines), 0o600)

	a3Logs := filepath.Join(AgyBrainRoot(a3Home), "agy3-conv", ".system_generated", "logs")
	_ = os.MkdirAll(a3Logs, 0o755)
	a3Lines := strings.Join([]string{
		`{"type":"USER_INPUT","workspace":` + mustJSON(ws) + `,"created_at":"2026-12-29T12:10:00Z","content":"agy3 复核多账号隔离"}`,
		`{"type":"PLANNER_RESPONSE","workspace":` + mustJSON(ws) + `,"created_at":"2026-12-29T12:10:05Z","response":"agy3 确认三端隔离生效"}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(a3Logs, "transcript.jsonl"), []byte(a3Lines), 0o600)

	eng := NewEngine(home, userHome)
	st := eng.SyncAllLocal(context.Background())
	if st.UpdatedConvs != 3 {
		t.Fatalf("expected all 3 isolated account transcripts indexed, got %+v", st)
	}
	for _, tc := range []struct {
		query string
		src   string
	}{
		{"唯一订单号防重放", SourceClaude},
		{"idx_orders_created", SourceCodex},
		{"agy3 确认三端隔离生效", SourceAgy},
	} {
		hits := eng.Search(SearchOptions{Query: tc.query, Workspace: ws, ForMCP: true})
		if len(hits) == 0 || hits[0].Source != tc.src {
			t.Fatalf("expected hit for %q from %s, got %+v", tc.query, tc.src, hits)
		}
	}

	// Memory hooks sync & remove across primary + claude2 + codex2 + agy3
	if _, err := SyncMemoryHooksWithProfiles(userHome, home); err != nil {
		t.Fatalf("SyncMemoryHooksWithProfiles: %v", err)
	}
	for _, p := range []string{
		filepath.Join(c2Home, ".claude", "CLAUDE.md"),
		filepath.Join(x2Home, ".codex", "AGENTS.md"),
		filepath.Join(a3Home, ".gemini", "GEMINI.md"),
	} {
		raw, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(raw), "memory_get") {
			t.Fatalf("expected memory hook written to %s, got %q err=%v", p, string(raw), err)
		}
	}
	if _, err := RemoveMemoryHooksWithProfiles(userHome, home); err != nil {
		t.Fatalf("RemoveMemoryHooksWithProfiles: %v", err)
	}
	for _, p := range []string{
		filepath.Join(c2Home, ".claude", "CLAUDE.md"),
		filepath.Join(x2Home, ".codex", "AGENTS.md"),
		filepath.Join(a3Home, ".gemini", "GEMINI.md"),
	} {
		raw, _ := os.ReadFile(p)
		if strings.Contains(string(raw), "memory_get") {
			t.Fatalf("expected memory hook removed from %s, still got %q", p, string(raw))
		}
	}
}
