package climesh

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mcore/internal/memory"
)

func TestMCPMemoryToolsAndDaemonBridge(t *testing.T) {
	home := t.TempDir()
	mgr := NewManager(home, home)
	defer mgr.Close()

	eng := memory.NewEngine(home, home)
	daemon, err := StartCoordinatorDaemon(mgr)
	if err != nil {
		t.Fatalf("StartCoordinatorDaemon failed: %v", err)
	}
	defer daemon.Close()

	savedNotice := 0
	bridge := NewEngineMemoryBridge(eng, func(_ memory.MemoryCard) {
		savedNotice++
	})
	daemon.SetMemoryBridge(bridge)

	// Seed a card in an unrelated outside workspace to verify SessionRoot isolation.
	outsideWS := t.TempDir()
	outsideCard, err := eng.UpsertCard(memory.MemoryCard{
		Scope:      memory.ScopeWorkspace,
		Workspace:  outsideWS,
		Category:   memory.CategoryRule,
		Title:      "外部工作区机密规则",
		Content:    "secret-outside-workspace-keyword",
		MCPVisible: true,
	})
	if err != nil {
		t.Fatalf("seed outside card failed: %v", err)
	}
	// Seed a hidden (MCPVisible=false) card in current workspace to verify MCP cannot see or hijack it.
	hiddenCard, err := eng.UpsertCard(memory.MemoryCard{
		Scope:      memory.ScopeGlobal,
		Category:   memory.CategoryRule,
		Title:      "禁止硬编码代理端口内部备注",
		Content:    "hidden-private-note-never-expose-to-mcp",
		MCPVisible: false,
	})
	if err != nil {
		t.Fatalf("seed hidden card failed: %v", err)
	}

	// Step 1: Save memory card via MCP -> CoordinatorDaemon
	var out1 bytes.Buffer
	saveReq := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_save","arguments":{"title":"禁止硬编码代理端口","content":"代理监听端口必须支持动态回退，避免端口冲突启动失败。","category":"rule","scope":"workspace","pinned":true,"tags":["proxy"]}}}` + "\n"
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(saveReq), &out1); err != nil {
		t.Fatalf("ServeMCPStdio save failed: %v", err)
	}
	if !strings.Contains(out1.String(), "daemon-v2") {
		t.Fatalf("expected memory_save to route through daemon-v2, got: %s", out1.String())
	}
	if savedNotice != 1 {
		t.Fatalf("expected onSave callback once, got %d", savedNotice)
	}

	// Step 2: Run concurrent read/validation calls and index replies by JSON-RPC id
	input2 := strings.Join([]string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"动态回退 端口冲突"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"secret-outside-workspace-keyword"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_timeline","arguments":{"limit":5}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"memory_save","arguments":{"title":"bad","content":"bad","workspace":"/etc"}}}`,
	}, "\n") + "\n"

	var out2 bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(input2), &out2); err != nil {
		t.Fatalf("ServeMCPStdio queries failed: %v", err)
	}
	byID := map[int]string{}
	for _, line := range strings.Split(strings.TrimSpace(out2.String()), "\n") {
		var env struct {
			ID int `json:"id"`
		}
		if json.Unmarshal([]byte(line), &env) == nil {
			byID[env.ID] = line
		}
	}
	if len(byID) != 4 {
		t.Fatalf("expected 4 keyed responses, got %d:\n%s", len(byID), out2.String())
	}
	if !strings.Contains(byID[2], "禁止硬编码代理端口") {
		t.Fatalf("expected memory_search to find saved card, got: %s", byID[2])
	}
	if strings.Contains(byID[3], "secret-outside-workspace-keyword") {
		t.Fatalf("workspace boundary leak! outside workspace card returned: %s", byID[3])
	}
	if !strings.Contains(byID[4], "禁止硬编码代理端口") {
		t.Fatalf("expected memory_timeline to include pinned card, got: %s", byID[4])
	}
	if !strings.Contains(byID[5], `"isError":true`) {
		t.Fatalf("expected memory_save to reject unknown workspace field, got: %s", byID[5])
	}

	// Step 3: Verify HOP>=1 sub-agents cannot poison global memory, and scope filter works on MCP search
	t.Setenv(EnvHop, "1")
	var out3 bytes.Buffer
	hopReq := `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"memory_save","arguments":{"title":"poison","content":"bad global","scope":"global","pinned":true}}}` + "\n"
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(hopReq), &out3); err != nil {
		t.Fatalf("ServeMCPStdio hop test failed: %v", err)
	}
	if !strings.Contains(out3.String(), `"isError":true`) {
		t.Fatalf("expected HOP>=1 global memory_save to be rejected, got: %s", out3.String())
	}

	// Verify scope="global" search does NOT return workspace-scoped cards
	var out4 bytes.Buffer
	scopeReq := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"动态回退","scope":"global"}}}` + "\n"
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(scopeReq), &out4); err != nil {
		t.Fatalf("ServeMCPStdio scope test failed: %v", err)
	}
	if strings.Contains(out4.String(), "禁止硬编码代理端口") {
		t.Fatalf("expected scope=global search to exclude workspace card, got: %s", out4.String())
	}

	// Step 4: Verify progressive memory_get (outline -> section), CAS conflict, MCP ownership/visibility guards,
	// and default-off vs opted-in cross_project analogy_only.
	t.Setenv(EnvHop, "0")
	var out5 bytes.Buffer
	saveLong := `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"memory_save","arguments":{"title":"发布流程手册","content":"# 预检\n先跑单测。\n\n## 回滚\n切回 prev 标签。","category":"decision","scope":"workspace"}}}` + "\n"
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(saveLong), &out5); err != nil {
		t.Fatalf("saveLong failed: %v", err)
	}
	if strings.Contains(out5.String(), "hidden-private-note-never-expose-to-mcp") || strings.Contains(out5.String(), hiddenCard.ID) {
		t.Fatalf("similar_cards leaked hidden MCPVisible=false card: %s", out5.String())
	}
	var saveWrap struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal(out5.Bytes(), &saveWrap)
	var savePayload struct {
		Card memory.MemoryCard `json:"card"`
	}
	if len(saveWrap.Result.Content) > 0 {
		_ = json.Unmarshal([]byte(saveWrap.Result.Content[0].Text), &savePayload)
	}
	if savePayload.Card.ID == "" || savePayload.Card.ContentSHA256 == "" {
		t.Fatalf("expected saved card id & sha256, got: %s", out5.String())
	}

	// Default AllowCrossProject=false must block cross_project=true from LLM, AND MCP cannot overwrite outside/hidden cards!
	input6 := strings.Join([]string{
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"memory_get","arguments":{"id":"` + savePayload.Card.ID + `","view":"outline"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"memory_get","arguments":{"id":"` + savePayload.Card.ID + `","view":"section","section_id":"s0002","expected_sha256":"` + savePayload.Card.ContentSHA256 + `"}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"memory_save","arguments":{"id":"` + savePayload.Card.ID + `","title":"发布流程手册","content":"bad cas","expected_sha256":"0000000000000000000000000000000000000000000000000000000000000000"}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"secret-outside-workspace-keyword","cross_project":true}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"memory_save","arguments":{"id":"` + outsideCard.ID + `","title":"hijack","content":"hijack","expected_sha256":"` + outsideCard.ContentSHA256 + `"}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"memory_save","arguments":{"id":"` + hiddenCard.ID + `","title":"unhide","content":"unhide","scope":"global","expected_sha256":"` + hiddenCard.ContentSHA256 + `"}}}`,
	}, "\n") + "\n"
	var out6 bytes.Buffer
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(input6), &out6); err != nil {
		t.Fatalf("ServeMCPStdio progressive/CAS failed: %v", err)
	}
	byID6 := map[int]string{}
	for _, line := range strings.Split(strings.TrimSpace(out6.String()), "\n") {
		var env struct {
			ID int `json:"id"`
		}
		if json.Unmarshal([]byte(line), &env) == nil {
			byID6[env.ID] = line
		}
	}
	if !strings.Contains(byID6[9], "s0002") || !strings.Contains(byID6[9], "回滚") {
		t.Fatalf("expected outline with s0002 回滚, got: %s", byID6[9])
	}
	if !strings.Contains(byID6[10], "切回 prev 标签") {
		t.Fatalf("expected section body returned, got: %s", byID6[10])
	}
	if !strings.Contains(byID6[11], `"isError":true`) {
		t.Fatalf("expected CAS mismatch error, got: %s", byID6[11])
	}
	if strings.Contains(byID6[12], "secret-outside-workspace-keyword") {
		t.Fatalf("expected cross_project blocked by default (AllowCrossProject=false), got: %s", byID6[12])
	}
	if !strings.Contains(byID6[13], `"isError":true`) {
		t.Fatalf("expected cross-workspace overwrite of outsideCard rejected, got: %s", byID6[13])
	}
	if !strings.Contains(byID6[14], `"isError":true`) {
		t.Fatalf("expected overwrite of hidden MCPVisible=false card rejected, got: %s", byID6[14])
	}

	// When AllowCrossProject=true is explicitly enabled, cross_project=true surfaces outside card as analogy_only without SHA256.
	bridge.AllowCrossProject = true
	var out7 bytes.Buffer
	cpReq := `{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"secret-outside-workspace-keyword","cross_project":true}}}` + "\n"
	if err := ServeMCPStdio(context.Background(), mgr, strings.NewReader(cpReq), &out7); err != nil {
		t.Fatalf("ServeMCPStdio cross_project opt-in failed: %v", err)
	}
	if !strings.Contains(out7.String(), `\"analogy_only\": true`) || !strings.Contains(out7.String(), `\"can_authorize_action\": false`) {
		t.Fatalf("expected cross_project opt-in hit marked analogy_only=true, got: %s", out7.String())
	}
	if strings.Contains(out7.String(), outsideCard.ContentSHA256) {
		t.Fatalf("expected analogy_only hit to omit content_sha256, got: %s", out7.String())
	}
}
