package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarkdownVaultBidirectionalSyncAndGitSnapshot(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	eng := NewEngine(home, home)

	saved, err := eng.UpsertCard(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws,
		Category:   CategoryDecision,
		Status:     StatusActive,
		Title:      "统一使用纯 Go 静态构建",
		Content:    "# 背景\n保持 CGO_ENABLED=0 以实现单文件绿色便携发布。\n\n## 约束\n禁止引入原生 C 库依赖。",
		Tags:       []string{"go", "build"},
		Pinned:     true,
		MCPVisible: true,
	})
	if err != nil {
		t.Fatalf("UpsertCard: %v", err)
	}
	if saved.VaultPath == "" || saved.ContentSHA256 == "" || saved.Revision != 1 {
		t.Fatalf("expected vault path, sha256, and revision=1, got %+v", saved)
	}

	mdPath := filepath.Join(eng.VaultDir(), filepath.FromSlash(saved.VaultPath))
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatalf("expected Markdown vault file created at %s: %v", mdPath, err)
	}
	if !strings.Contains(string(raw), "status: \"active\"") || !strings.Contains(string(raw), "保持 CGO_ENABLED=0") {
		t.Fatalf("unexpected Markdown content:\n%s", string(raw))
	}

	// Simulate human editing the Markdown file directly in Obsidian/VS Code.
	edited := strings.ReplaceAll(string(raw), "禁止引入原生 C 库依赖。", "禁止引入原生 C 库依赖，并要求双端交叉编译通过。")
	if err := os.WriteFile(mdPath, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := eng.SyncVaultFromDisk()
	if err != nil {
		t.Fatalf("SyncVaultFromDisk: %v", err)
	}
	if st.Updated != 1 {
		t.Fatalf("expected 1 updated card from Markdown vault, got %+v", st)
	}
	hits := eng.Search(SearchOptions{Query: "双端交叉编译通过", Workspace: ws})
	if len(hits) == 0 || hits[0].ID != saved.ID {
		t.Fatalf("expected BM25 search to reflect edited Markdown vault, got %+v", hits)
	}

	// Git snapshot (skip if git not installed in test container).
	if findVaultGitBinary() != "" {
		hash, err := eng.CommitVaultSnapshot("initial test snapshot")
		if err != nil {
			t.Fatalf("CommitVaultSnapshot: %v", err)
		}
		if hash == "" || hash == "clean" {
			t.Fatalf("expected git commit hash, got %q", hash)
		}
		hash2, err := eng.CommitVaultSnapshot("second clean snapshot")
		if err != nil || hash2 != "clean" {
			t.Fatalf("expected clean on unchanged vault, got hash=%q err=%v", hash2, err)
		}
	}
}

func TestCASConflictPrewriteReconcileStatusAndNoiseFloor(t *testing.T) {
	home := t.TempDir()
	ws1 := t.TempDir()
	ws2 := t.TempDir()
	eng := NewEngine(home, home)

	// 1. Create active card and verify prewrite duplicate detection.
	out1, err := eng.SaveCardChecked(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws1,
		Category:   CategoryRule,
		Title:      "PostgreSQL 连接池复用规则",
		Content:    "生产环境优先复用宿主机 PostgreSQL 19 实例，不新增容器。",
		MCPVisible: true,
	}, SaveCardOptions{CheckDuplicates: true})
	if err != nil || !out1.Created {
		t.Fatalf("SaveCardChecked #1: out=%+v err=%v", out1, err)
	}

	outDup, err := eng.SaveCardChecked(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws1,
		Category:   CategoryRule,
		Title:      "PostgreSQL 连接池复用规则补充",
		Content:    "生产环境优先复用宿主机 PostgreSQL 19 实例，独立建库不新建容器。",
		MCPVisible: true,
	}, SaveCardOptions{CheckDuplicates: true})
	if err != nil {
		t.Fatalf("SaveCardChecked dup: %v", err)
	}
	if len(outDup.SimilarCards) == 0 || outDup.SimilarCards[0].ID != out1.Card.ID {
		t.Fatalf("expected prewrite reconciliation to flag %s, got %+v", out1.Card.ID, outDup.SimilarCards)
	}

	// 2. CAS optimistic lock rejects stale expected_sha256 and succeeds with current sha256.
	_, err = eng.SaveCardChecked(MemoryCard{
		ID:         out1.Card.ID,
		Scope:      ScopeWorkspace,
		Workspace:  ws1,
		Category:   CategoryRule,
		Title:      out1.Card.Title,
		Content:    "stale write",
		MCPVisible: true,
	}, SaveCardOptions{ExpectedSHA256: strings.Repeat("0", 64)})
	var conflictErr CardConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected CardConflictError, got %v", err)
	}

	out2, err := eng.SaveCardChecked(MemoryCard{
		ID:         out1.Card.ID,
		Scope:      ScopeWorkspace,
		Workspace:  ws1,
		Category:   CategoryRule,
		Title:      out1.Card.Title,
		Content:    "生产环境优先复用宿主机 PostgreSQL 19 实例，max_connections=300。",
		MCPVisible: true,
	}, SaveCardOptions{ExpectedSHA256: out1.Card.ContentSHA256})
	if err != nil || out2.Card.Revision != 2 {
		t.Fatalf("CAS update failed: out=%+v err=%v", out2, err)
	}

	// 3. Status lifecycle: pending_verification -> can_authorize_action=false; outdated -> hidden by default.
	pend, err := eng.SetCardStatus(outDup.Card.ID, StatusPendingVerification)
	if err != nil || pend.Status != StatusPendingVerification {
		t.Fatalf("SetCardStatus pending: %+v err=%v", pend, err)
	}
	hits := eng.Search(SearchOptions{Query: "PostgreSQL", Workspace: ws1, ForMCP: true})
	var sawActive, sawPending bool
	for _, h := range hits {
		if h.ID == out1.Card.ID && h.CanAuthorizeAction {
			sawActive = true
		}
		if h.ID == outDup.Card.ID && !h.CanAuthorizeAction && h.Status == StatusPendingVerification {
			sawPending = true
		}
	}
	if !sawActive || !sawPending {
		t.Fatalf("expected active(authorize=true) & pending(authorize=false), got %+v", hits)
	}

	if _, err := eng.SetCardStatus(outDup.Card.ID, StatusOutdated); err != nil {
		t.Fatal(err)
	}
	hitsActiveOnly := eng.Search(SearchOptions{Query: "PostgreSQL", Workspace: ws1, ForMCP: true})
	for _, h := range hitsActiveOnly {
		if h.ID == outDup.Card.ID {
			t.Fatalf("expected outdated card hidden by default")
		}
	}
	hitsWithInactive := eng.Search(SearchOptions{Query: "PostgreSQL", Workspace: ws1, IncludeInactive: true, ForMCP: true})
	foundOutdated := false
	for _, h := range hitsWithInactive {
		if h.ID == outDup.Card.ID {
			foundOutdated = true
		}
	}
	if !foundOutdated {
		t.Fatalf("expected outdated card returned when IncludeInactive=true")
	}

	// 4. Cross-project analogy_only isolation & preference exclusion.
	otherCard, err := eng.UpsertCard(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws2,
		Category:   CategoryDecision,
		Title:      "PostgreSQL 分区策略参考",
		Content:    "另一个项目的 PostgreSQL 分区经验。",
		MCPVisible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	prefCard, err := eng.UpsertCard(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws1,
		Category:   CategoryPreference,
		Title:      "PostgreSQL 输出格式偏好",
		Content:    "回复 PostgreSQL 结论时用中文表格。",
		MCPVisible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hitsNoise := eng.Search(SearchOptions{
		Query:              "PostgreSQL",
		Workspace:          ws1,
		ExcludePreferences: true,
		CrossProject:       true,
		ForMCP:             true,
	})
	sawOtherAnalogy := false
	for _, h := range hitsNoise {
		if h.ID == prefCard.ID {
			t.Fatalf("expected preference card excluded when ExcludePreferences=true")
		}
		if h.ID == otherCard.ID {
			if !h.AnalogyOnly || h.CanAuthorizeAction {
				t.Fatalf("expected cross-project hit marked analogy_only=true & can_authorize_action=false, got %+v", h)
			}
			sawOtherAnalogy = true
		}
	}
	if !sawOtherAnalogy {
		t.Fatalf("expected cross-project card surfaced as analogy when CrossProject=true")
	}
}

func TestProgressiveOutlineSectionReadAndThreeCLIHooks(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	eng := NewEngine(home, home)

	longContent := "前言摘要。\n\n# 架构设计\n使用纯 Go 实现无外部依赖。\n\n## 安全边界\n所有路径严格限制在根目录内。\n```bash\n# 代码块里的井号不是标题\necho ok\n```\n\n## 部署步骤\n1. 先跑单测\n2. 蓝绿切换"
	card, err := eng.UpsertCard(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws,
		Category:   CategoryDecision,
		Title:      "架构与部署规范",
		Content:    longContent,
		MCPVisible: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	outline, err := eng.ReadCardProgressive(card.ID, "outline", "", "", 0, 0, ws, false, true)
	if err != nil {
		t.Fatalf("ReadCardProgressive outline: %v", err)
	}
	if len(outline.Sections) != 4 { // s0000 前言 + 3 headings (ignoring # inside fenced code block)
		t.Fatalf("expected 4 sections, got %+v", outline.Sections)
	}

	sec, err := eng.ReadCardProgressive(card.ID, "section", "s0002", outline.ContentSHA256, 0, 500, ws, false, true)
	if err != nil {
		t.Fatalf("ReadCardProgressive section: %v", err)
	}
	if sec.SectionTitle != "安全边界" || !strings.Contains(sec.Content, "所有路径严格限制") {
		t.Fatalf("unexpected section content: %+v", sec)
	}

	// Wrong expected_sha256 rejected with CardConflictError.
	if _, err := eng.ReadCardProgressive(card.ID, "section", "s0002", strings.Repeat("f", 64), 0, 500, ws, false, true); err == nil {
		t.Fatal("expected stale expected_sha256 error")
	}

	// Three-CLI memory hook sync & clean removal preserving user's own rules.
	userHome := t.TempDir()
	claudeMD := filepath.Join(userHome, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(claudeMD), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeMD, []byte("# My Custom Rules\nAlways keep this.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := SyncMemoryHooks(userHome)
	if err != nil || !st.Claude || !st.Codex || !st.Agy {
		t.Fatalf("expected all 3 CLI memory hooks synced, got %+v err=%v", st, err)
	}
	raw, _ := os.ReadFile(claudeMD)
	if !strings.Contains(string(raw), "Always keep this.") || !strings.Contains(string(raw), "memory_get") {
		t.Fatalf("expected user rules preserved alongside MCore block, got:\n%s", string(raw))
	}
	st2, err := RemoveMemoryHooks(userHome)
	if err != nil || st2.Claude || st2.Codex || st2.Agy {
		t.Fatalf("expected all 3 CLI memory hooks removed, got %+v err=%v", st2, err)
	}
	rawAfter, _ := os.ReadFile(claudeMD)
	if strings.TrimSpace(string(rawAfter)) != "# My Custom Rules\nAlways keep this." {
		t.Fatalf("expected exact original user CLAUDE.md preserved after removal, got %q", string(rawAfter))
	}

	// Extra agy home (agy2) also gets synced and cleanly removed.
	agy2Home := t.TempDir()
	stExtra, err := SyncMemoryHooks(userHome, agy2Home)
	if err != nil || !stExtra.Agy {
		t.Fatalf("SyncMemoryHooks with extra agy home: %+v err=%v", stExtra, err)
	}
	agy2MD := filepath.Join(agy2Home, ".gemini", "GEMINI.md")
	if b, err := os.ReadFile(agy2MD); err != nil || !strings.Contains(string(b), "memory_get") {
		t.Fatalf("expected agy2 GEMINI.md hook written, got %q err=%v", string(b), err)
	}
	if _, err := RemoveMemoryHooks(userHome, agy2Home); err != nil {
		t.Fatalf("RemoveMemoryHooks with extra agy home: %v", err)
	}
	if b, _ := os.ReadFile(agy2MD); strings.Contains(string(b), "memory_get") {
		t.Fatalf("expected agy2 GEMINI.md hook removed, still got %q", string(b))
	}
}

func TestObsidianEditPreservedAcrossExportAndCAS(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	eng := NewEngine(home, home)

	saved, err := eng.UpsertCard(MemoryCard{
		Scope:      ScopeWorkspace,
		Workspace:  ws,
		Category:   CategoryDecision,
		Title:      "Obsidian 双向同步不丢改动",
		Content:    "# 初始章节\n原始内容",
		MCPVisible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mdPath := filepath.Join(eng.VaultDir(), filepath.FromSlash(saved.VaultPath))
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate user editing the .md file externally without clicking Reload in GUI.
	edited := strings.ReplaceAll(string(raw), "原始内容", "用户在 Obsidian 里刚改的内容")
	if err := os.WriteFile(mdPath, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. ExportAllCardsToVault must ingest external edit first instead of clobbering it.
	if _, err := eng.ExportAllCardsToVault(); err != nil {
		t.Fatalf("ExportAllCardsToVault: %v", err)
	}
	afterExport, err := os.ReadFile(mdPath)
	if err != nil || !strings.Contains(string(afterExport), "用户在 Obsidian 里刚改的内容") {
		t.Fatalf("ExportAllCardsToVault clobbered external Obsidian edit: %q err=%v", string(afterExport), err)
	}

	// 2. Edit again externally, then ReadCardProgressive -> SaveCardChecked with returned sha256 must succeed without deadlock.
	edited2 := strings.ReplaceAll(string(afterExport), "用户在 Obsidian 里刚改的内容", "第二次 Obsidian 编辑")
	if err := os.WriteFile(mdPath, []byte(edited2), 0o600); err != nil {
		t.Fatal(err)
	}
	view, err := eng.ReadCardProgressive(saved.ID, "full", "", "", 0, 2000, ws, false, true)
	if err != nil {
		t.Fatalf("ReadCardProgressive: %v", err)
	}
	if !strings.Contains(view.Content, "第二次 Obsidian 编辑") {
		t.Fatalf("expected live md edit in ReadCardProgressive, got %q", view.Content)
	}
	out, err := eng.SaveCardChecked(MemoryCard{
		ID:         saved.ID,
		Scope:      ScopeWorkspace,
		Workspace:  ws,
		Category:   CategoryDecision,
		Title:      saved.Title,
		Content:    view.Content + "\n追加一行",
		MCPVisible: true,
	}, SaveCardOptions{
		ExpectedSHA256:  view.ContentSHA256,
		ForMCP:          true,
		CallerWorkspace: ws,
	})
	if err != nil {
		t.Fatalf("SaveCardChecked after live Obsidian edit failed: %v", err)
	}
	if !strings.Contains(out.Card.Content, "追加一行") {
		t.Fatalf("expected updated content, got %+v", out.Card)
	}
}
