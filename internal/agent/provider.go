package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"mcore/internal/llm"
)

// Provider streams assistant completions for a conversation history.
type Provider interface {
	Stream(ctx context.Context, req CompletionRequest, onDelta func(StreamDelta)) (Message, error)
}

// CompletionRequest holds model parameters, messages, and available tools.
type CompletionRequest struct {
	Model    string
	Messages []Message
	Tools    []ToolSpec
}

// StreamDelta is an incremental reasoning or text chunk from the provider.
type StreamDelta struct {
	Reasoning string
	Text      string
}

// OpenAIProvider implements OpenAI / DeepSeek / OpenRouter / Ollama compatible SSE streaming
// with tool calling, reasoning extraction, multimodal fallback, and optional proxy routing.
type OpenAIProvider struct {
	BaseURL string
	APIKey  string
	Client  *http.Client
}

// NewOpenAIProvider creates a streaming provider optionally routed via proxyFn.
func NewOpenAIProvider(baseURL, apiKey string, proxyFn func(*http.Request) (*url.URL, error)) *OpenAIProvider {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyFn != nil {
		tr.Proxy = proxyFn
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	return &OpenAIProvider{
		BaseURL: base,
		APIKey:  strings.TrimSpace(apiKey),
		Client:  &http.Client{Transport: tr, Timeout: 0},
	}
}

type openAIPayload struct {
	Model    string          `json:"model"`
	Messages []openAIMessage `json:"messages"`
	Tools    []openAITool    `json:"tools,omitempty"`
	Stream   bool            `json:"stream"`
}

type openAIMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type openAITool struct {
	Type     string   `json:"type"`
	Function ToolSpec `json:"function"`
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			Thinking         string `json:"thinking"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

type thinkStreamSplitter struct {
	inThink bool
	pending string
}

func (s *thinkStreamSplitter) Feed(chunk string) (reasoning string, text string) {
	if chunk == "" {
		return "", ""
	}
	buf := s.pending + chunk
	s.pending = ""
	var rBuf, tBuf strings.Builder
	for len(buf) > 0 {
		if !s.inThink {
			idx := strings.Index(buf, "<think>")
			if idx >= 0 {
				tBuf.WriteString(buf[:idx])
				buf = buf[idx+len("<think>"):]
				s.inThink = true
				continue
			}
			hold := partialTagSuffix(buf, "<think>")
			tBuf.WriteString(buf[:len(buf)-hold])
			s.pending = buf[len(buf)-hold:]
			break
		}
		idx := strings.Index(buf, "</think>")
		if idx >= 0 {
			rBuf.WriteString(buf[:idx])
			buf = buf[idx+len("</think>"):]
			s.inThink = false
			continue
		}
		hold := partialTagSuffix(buf, "</think>")
		rBuf.WriteString(buf[:len(buf)-hold])
		s.pending = buf[len(buf)-hold:]
		break
	}
	return rBuf.String(), tBuf.String()
}

func (s *thinkStreamSplitter) Flush() (reasoning string, text string) {
	rem := s.pending
	s.pending = ""
	if rem == "" {
		return "", ""
	}
	if s.inThink {
		return rem, ""
	}
	return "", rem
}

func partialTagSuffix(s, tag string) int {
	maxLen := len(tag) - 1
	if len(s) < maxLen {
		maxLen = len(s)
	}
	for n := maxLen; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

// Stream performs an SSE Chat Completions request with graceful text-only fallback
// when an endpoint rejects multimodal image_url blocks.
func (p *OpenAIProvider) Stream(ctx context.Context, req CompletionRequest, onDelta func(StreamDelta)) (Message, error) {
	if p.APIKey == "" && !strings.Contains(p.BaseURL, "127.0.0.1") && !strings.Contains(p.BaseURL, "localhost") {
		return Message{}, fmt.Errorf("未配置 API Key，请先在「大模型与主题设置」中填入 API Key")
	}
	if strings.TrimSpace(req.Model) == "" {
		return Message{}, fmt.Errorf("未指定对话模型，请先在「大模型与主题设置」中填写模型名称")
	}
	hasImages := false
	for _, m := range req.Messages {
		if m.Role == "user" && len(m.Images) > 0 {
			hasImages = true
			break
		}
	}
	msg, status, err := p.streamOnce(ctx, req, hasImages, onDelta)
	if err != nil && hasImages && (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) {
		msg, _, err = p.streamOnce(ctx, req, false, onDelta)
	}
	return msg, err
}

func (p *OpenAIProvider) streamOnce(ctx context.Context, req CompletionRequest, allowImages bool, onDelta func(StreamDelta)) (Message, int, error) {
	msgs := make([]openAIMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		om := openAIMessage{
			Role:       m.Role,
			Content:    m.Content,
			ToolCalls:  m.ToolCalls,
			ToolCallID: m.ToolCallID,
			Name:       m.ToolName,
		}
		if m.Role == "assistant" && m.Content == "" && len(m.ToolCalls) > 0 {
			om.Content = nil
		}
		if m.Role == "user" && len(m.Images) > 0 {
			if allowImages {
				parts := make([]map[string]any, 0, len(m.Images)+1)
				if strings.TrimSpace(m.Content) != "" {
					parts = append(parts, map[string]any{"type": "text", "text": m.Content})
				}
				for _, img := range m.Images {
					if strings.TrimSpace(img.DataURL) != "" {
						parts = append(parts, map[string]any{
							"type": "image_url",
							"image_url": map[string]any{
								"url":    img.DataURL,
								"detail": "auto",
							},
						})
					}
				}
				om.Content = parts
			} else {
				var fb strings.Builder
				for _, img := range m.Images {
					fmt.Fprintf(&fb, "[附加图片: %s（当前模型仅支持文本模式）]\n", img.Name)
				}
				om.Content = fb.String() + m.Content
			}
		}
		msgs = append(msgs, om)
	}

	var tools []openAITool
	for _, t := range req.Tools {
		tools = append(tools, openAITool{Type: "function", Function: t})
	}
	payload := openAIPayload{
		Model:    req.Model,
		Messages: msgs,
		Tools:    tools,
		Stream:   true,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return Message{}, 0, err
	}

	endpoint := p.BaseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return Message{}, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if p.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	resp, err := p.Client.Do(httpReq)
	if err != nil {
		return Message{}, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return Message{}, resp.StatusCode, fmt.Errorf("%s", llm.ExtractAPIError(resp.StatusCode, body))
	}

	// Graceful fallback if endpoint returns non-streaming JSON.
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "application/json") {
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if rerr != nil {
			return Message{}, resp.StatusCode, rerr
		}
		var full struct {
			Choices []struct {
				Message struct {
					Content          string     `json:"content"`
					ReasoningContent string     `json:"reasoning_content"`
					ToolCalls        []ToolCall `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &full); err != nil || len(full.Choices) == 0 {
			return Message{}, resp.StatusCode, fmt.Errorf("解析模型回复失败")
		}
		m := full.Choices[0].Message
		if onDelta != nil {
			if m.ReasoningContent != "" {
				onDelta(StreamDelta{Reasoning: m.ReasoningContent})
			}
			if m.Content != "" {
				onDelta(StreamDelta{Text: m.Content})
			}
		}
		return Message{
			Role:      "assistant",
			Content:   m.Content,
			Reasoning: m.ReasoningContent,
			ToolCalls: m.ToolCalls,
		}, resp.StatusCode, nil
	}

	var (
		textBuf      strings.Builder
		reasoningBuf strings.Builder
		tcMap        = map[int]*ToolCall{}
		maxIdx       = -1
		splitter     thinkStreamSplitter
	)

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk sseChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil || len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		rDelta := delta.ReasoningContent
		if rDelta == "" {
			rDelta = delta.Reasoning
		}
		if rDelta == "" {
			rDelta = delta.Thinking
		}
		if rDelta != "" {
			reasoningBuf.WriteString(rDelta)
			if onDelta != nil {
				onDelta(StreamDelta{Reasoning: rDelta})
			}
		}
		if delta.Content != "" {
			tagReason, tagText := splitter.Feed(delta.Content)
			if tagReason != "" {
				reasoningBuf.WriteString(tagReason)
				if onDelta != nil {
					onDelta(StreamDelta{Reasoning: tagReason})
				}
			}
			if tagText != "" {
				textBuf.WriteString(tagText)
				if onDelta != nil {
					onDelta(StreamDelta{Text: tagText})
				}
			}
		}
		for _, tc := range delta.ToolCalls {
			if tc.Index > maxIdx {
				maxIdx = tc.Index
			}
			cur, ok := tcMap[tc.Index]
			if !ok {
				cur = &ToolCall{Type: "function"}
				tcMap[tc.Index] = cur
			}
			if tc.ID != "" {
				cur.ID = tc.ID
			}
			if tc.Type != "" {
				cur.Type = tc.Type
			}
			if tc.Function.Name != "" {
				cur.Function.Name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				cur.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Message{}, resp.StatusCode, err
	}
	if remReason, remText := splitter.Flush(); remReason != "" || remText != "" {
		if remReason != "" {
			reasoningBuf.WriteString(remReason)
			if onDelta != nil {
				onDelta(StreamDelta{Reasoning: remReason})
			}
		}
		if remText != "" {
			textBuf.WriteString(remText)
			if onDelta != nil {
				onDelta(StreamDelta{Text: remText})
			}
		}
	}

	var calls []ToolCall
	for i := 0; i <= maxIdx; i++ {
		if tc, ok := tcMap[i]; ok {
			if tc.ID == "" {
				tc.ID = fmt.Sprintf("call_%d", i+1)
			}
			calls = append(calls, *tc)
		}
	}
	return Message{
		Role:      "assistant",
		Content:   textBuf.String(),
		Reasoning: reasoningBuf.String(),
		ToolCalls: calls,
	}, resp.StatusCode, nil
}
