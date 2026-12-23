package opsagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeEndpointAndSnippets(t *testing.T) {
	ep, err := NormalizeEndpoint("ops.example.com")
	if err != nil || ep != "https://ops.example.com/mcp" {
		t.Fatalf("unexpected endpoint: %q err=%v", ep, err)
	}
	ep2, err := NormalizeEndpoint("http://127.0.0.1:18923/custom/mcp/")
	if err != nil || ep2 != "http://127.0.0.1:18923/custom/mcp" {
		t.Fatalf("unexpected custom endpoint: %q err=%v", ep2, err)
	}
	if _, err := NormalizeEndpoint("ftp://bad.example.com"); err == nil {
		t.Fatalf("expected ftp scheme rejected")
	}

	masked := BuildClientSnippet("antigravity", "ops.example.com", "odmcp_1234567890abcdef", false)
	if strings.Contains(masked, "odmcp_1234567890abcdef") || !strings.Contains(masked, "https://ops.example.com/mcp") {
		t.Fatalf("expected masked token in snippet, got:\n%s", masked)
	}
	plain := BuildClientSnippet("claude", "ops.example.com", "odmcp_1234567890abcdef", true)
	if !strings.Contains(plain, "Bearer odmcp_1234567890abcdef") {
		t.Fatalf("expected plaintext token when reveal=true, got:\n%s", plain)
	}
}

func TestStreamableHTTPMCPClientEndToEnd(t *testing.T) {
	const wantToken = "odmcp_test_secret_token_123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-42")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"serverInfo":      map[string]any{"name": "opsdock", "version": "1.0.203"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusNoContent)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "list_servers",
							"description": "列出受管实例",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						},
						{
							"name":        "exec_command",
							"description": "执行远程命令",
							"inputSchema": map[string]any{
								"type":       "object",
								"required":   []string{"target", "command"},
								"properties": map[string]any{"target": map[string]any{"type": "string"}, "command": map[string]any{"type": "string"}},
							},
						},
					},
				},
			})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			var text string
			switch p.Name {
			case "list_servers":
				text = `[{"id":7,"name":"hk-edge-01","agent_id":"ag-007","public_ip":"203.0.113.7","os_name":"linux","arch":"amd64","online":true,"latency_ms":28,"agent_version":"v1.0.203"}]`
			case "exec_command":
				text = `{"ok":true,"exit_code":0,"stdout":"Linux hk-edge-01\n","stderr":"","truncated":false}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": text}},
				},
			})
		}
	}))
	defer srv.Close()

	cli, err := NewClient(srv.URL+"/mcp", wantToken, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	ctx := context.Background()
	info, err := cli.Initialize(ctx)
	if err != nil || info.Name != "opsdock" {
		t.Fatalf("Initialize failed: info=%+v err=%v", info, err)
	}
	tools, err := cli.ListTools(ctx)
	if err != nil || len(tools) != 2 {
		t.Fatalf("ListTools failed: len=%d err=%v", len(tools), err)
	}
	if def := BuildDefaultArgsJSON(tools[1].InputSchema); !strings.Contains(def, `"command"`) {
		t.Fatalf("expected required fields in default JSON, got:\n%s", def)
	}

	servers, err := cli.ListServers(ctx)
	if err != nil || len(servers) != 1 || servers[0].Name != "hk-edge-01" || !servers[0].Online {
		t.Fatalf("ListServers failed: %+v err=%v", servers, err)
	}
	execRes, err := cli.ExecCommand(ctx, servers[0].TargetKey(), "uname -a", 15)
	if err != nil || !execRes.OK || !strings.Contains(execRes.Stdout, "hk-edge-01") {
		t.Fatalf("ExecCommand failed: %+v err=%v", execRes, err)
	}
}

func TestSyncAndRemoveMCPAcrossCLIsPreservesExistingEntries(t *testing.T) {
	home := t.TempDir()
	// Seed preexisting mcore-cli-mesh entry in codex & agy to verify zero clobbering.
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("[mcp_servers.mcore-cli-mesh]\ncommand = \"MCore.exe\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	updated, err := SyncMCPToCLIs(home, "opsdock", "ops.example.com", "odmcp_abc123")
	if err != nil || len(updated) != 3 {
		t.Fatalf("SyncMCPToCLIs failed: updated=%v err=%v", updated, err)
	}

	codexAfter, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if !strings.Contains(string(codexAfter), "[mcp_servers.mcore-cli-mesh]") || !strings.Contains(string(codexAfter), "[mcp_servers.opsdock]") {
		t.Fatalf("codex config.toml missing expected sections:\n%s", string(codexAfter))
	}

	removed, err := RemoveMCPFromCLIs(home, "opsdock")
	if err != nil || len(removed) != 3 {
		t.Fatalf("RemoveMCPFromCLIs failed: removed=%v err=%v", removed, err)
	}
	codexRemoved, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if strings.Contains(string(codexRemoved), "[mcp_servers.opsdock]") || !strings.Contains(string(codexRemoved), "[mcp_servers.mcore-cli-mesh]") {
		t.Fatalf("codex removal corrupted config:\n%s", string(codexRemoved))
	}
}
