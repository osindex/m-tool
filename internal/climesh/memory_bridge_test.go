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
	daemon.SetMemoryBridge(NewEngineMemoryBridge(eng, func(_ memory.MemoryCard) {
		savedNotice++
	}))

	// Seed a card in an unrelated outside workspace to verify SessionRoot isolation.
	outsideWS := t.TempDir()
	_, err = eng.UpsertCard(memory.MemoryCard{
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
}
