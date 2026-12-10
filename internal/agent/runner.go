package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Runner orchestrates multi-turn streaming LLM responses and workspace tool execution.
type Runner struct {
	Provider   Provider
	Model      string
	Tools      []Tool
	RequireAsk bool
	Approve    ApprovalFunc
	MaxTurns   int
}

// Run executes the agent loop starting from history and returns all newly generated messages.
func (r *Runner) Run(ctx context.Context, history []Message, emit func(StreamEvent)) ([]Message, error) {
	maxTurns := r.MaxTurns
	if maxTurns <= 0 {
		maxTurns = 12
	}
	toolMap := make(map[string]Tool, len(r.Tools))
	specs := make([]ToolSpec, 0, len(r.Tools))
	for _, t := range r.Tools {
		sp := t.Spec()
		toolMap[sp.Name] = t
		specs = append(specs, sp)
	}

	convo := append([]Message(nil), history...)
	var produced []Message

	for turn := 0; turn < maxTurns; turn++ {
		if ctx.Err() != nil {
			return produced, ctx.Err()
		}
		if emit != nil {
			emit(StreamEvent{Kind: EventAssistantStart})
		}
		msg, err := r.Provider.Stream(ctx, CompletionRequest{
			Model:    r.Model,
			Messages: convo,
			Tools:    specs,
		}, func(d StreamDelta) {
			if emit == nil {
				return
			}
			if d.Reasoning != "" {
				emit(StreamEvent{Kind: EventReasoningDelta, Text: d.Reasoning})
			}
			if d.Text != "" {
				emit(StreamEvent{Kind: EventTextDelta, Text: d.Text})
			}
		})
		if err != nil {
			if emit != nil {
				emit(StreamEvent{Kind: EventError, Err: err})
			}
			return produced, err
		}

		convo = append(convo, msg)
		produced = append(produced, msg)

		if len(msg.ToolCalls) == 0 {
			if emit != nil {
				emit(StreamEvent{Kind: EventTurnComplete, Message: &msg})
			}
			return produced, nil
		}

		for i := range msg.ToolCalls {
			tc := msg.ToolCalls[i]
			if emit != nil {
				emit(StreamEvent{Kind: EventToolStart, ToolCall: &tc})
			}

			tool, ok := toolMap[tc.Function.Name]
			var out ToolOutput
			if !ok {
				out = ToolOutput{Content: fmt.Sprintf("未知工具: %s", tc.Function.Name), IsError: true}
			} else {
				spec := tool.Spec()
				allowed := true
				if r.RequireAsk && spec.RequiresApproval && r.Approve != nil {
					okApprove, aerr := r.Approve(ctx, ApprovalRequest{
						ToolName:  spec.Name,
						Source:    spec.Source,
						Arguments: tc.Function.Arguments,
						Summary:   summarizeArgs(spec.Name, tc.Function.Arguments),
					})
					if aerr != nil {
						return produced, aerr
					}
					allowed = okApprove
				}
				if !allowed {
					out = ToolOutput{Content: "用户拒绝了本次工具执行。", IsError: true}
				} else {
					rawArgs := json.RawMessage(tc.Function.Arguments)
					if len(strings.TrimSpace(string(rawArgs))) == 0 {
						rawArgs = json.RawMessage("{}")
					}
					out = tool.Execute(ctx, rawArgs)
				}
			}

			if out.FileChange != nil && emit != nil {
				emit(StreamEvent{Kind: EventFileChanged, FileChange: out.FileChange})
			}
			if emit != nil {
				emit(StreamEvent{Kind: EventToolDone, ToolCall: &tc, ToolOutput: &out})
			}

			toolMsg := Message{
				Role:       "tool",
				Content:    out.Content,
				ToolCallID: tc.ID,
				ToolName:   tc.Function.Name,
			}
			convo = append(convo, toolMsg)
			produced = append(produced, toolMsg)
		}
	}

	err := fmt.Errorf("已达到最大工具调用轮次 (%d)", maxTurns)
	if emit != nil {
		emit(StreamEvent{Kind: EventError, Err: err})
	}
	return produced, err
}

func summarizeArgs(name, raw string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		if len(raw) > 120 {
			return raw[:120] + "…"
		}
		return raw
	}
	switch name {
	case "write_file", "edit_file":
		if p, ok := m["path"].(string); ok {
			return "修改文件: " + p
		}
	case "run_command":
		if c, ok := m["command"].(string); ok {
			return "执行命令: " + c
		}
	}
	if len(raw) > 120 {
		return raw[:120] + "…"
	}
	return raw
}
