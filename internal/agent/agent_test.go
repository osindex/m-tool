package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunnerToolEditFileAndStreaming(t *testing.T) {
	ws := t.TempDir()
	targetFile := filepath.Join(ws, "hello.txt")
	if err := os.WriteFile(targetFile, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// Turn 1: model streams reasoning + tool call to edit_file
			chunk1 := map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"reasoning_content": "先修改 hello.txt",
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_1",
							"type":  "function",
							"function": map[string]any{
								"name":      "edit_file",
								"arguments": `{"path":"hello.txt","target":"world","replacement":"mcore"}`,
							},
						}},
					},
				}},
			}
			b, _ := json.Marshal(chunk1)
			_, _ = w.Write([]byte("data: " + string(b) + "\n\ndata: [DONE]\n\n"))
			return
		}
		// Turn 2: final reply with inline <think> tag
		chunk2 := map[string]any{
			"choices": []map[string]any{{
				"delta": map[string]any{
					"content": "<think>确认完成</think>已将 hello.txt 更新为 hello mcore。",
				},
			}},
		}
		b, _ := json.Marshal(chunk2)
		_, _ = w.Write([]byte("data: " + string(b) + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	prov := NewOpenAIProvider(srv.URL, "sk-test", nil)
	runner := &Runner{
		Provider:   prov,
		Model:      "gpt-4.1-mini",
		Tools:      BuiltinTools(func() string { return ws }),
		RequireAsk: false,
	}

	var gotChange *FileChange
	var streamedText strings.Builder
	var streamedReason strings.Builder
	_, err := runner.Run(context.Background(), []Message{
		{Role: "user", Content: "把 hello.txt 中的 world 改成 mcore"},
	}, func(ev StreamEvent) {
		switch ev.Kind {
		case EventTextDelta:
			streamedText.WriteString(ev.Text)
		case EventReasoningDelta:
			streamedReason.WriteString(ev.Text)
		case EventFileChanged:
			gotChange = ev.FileChange
		}
	})
	if err != nil {
		t.Fatalf("runner.Run failed: %v", err)
	}
	if gotChange == nil || gotChange.RelPath != "hello.txt" || !strings.Contains(gotChange.After, "hello mcore") {
		t.Fatalf("expected FileChange for hello.txt, got %+v", gotChange)
	}
	if !strings.Contains(streamedText.String(), "hello mcore") {
		t.Fatalf("unexpected final text: %q", streamedText.String())
	}
	if !strings.Contains(streamedReason.String(), "先修改") || !strings.Contains(streamedReason.String(), "确认完成") {
		t.Fatalf("unexpected reasoning text: %q", streamedReason.String())
	}
	diskBytes, err := os.ReadFile(targetFile)
	if err != nil || string(diskBytes) != "hello mcore\n" {
		t.Fatalf("expected updated file on disk, got %q err=%v", string(diskBytes), err)
	}
}
