package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Message represents a single Chat Completions message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Client talks to any OpenAI-compatible /v1 API (OpenAI, DeepSeek, OpenRouter, Ollama, custom relays).
type Client struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// NewClient creates a client optionally routing requests through proxyFn.
func NewClient(baseURL, apiKey string, proxyFn func(*http.Request) (*url.URL, error)) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyFn != nil {
		tr.Proxy = proxyFn
	}
	return &Client{
		BaseURL: normalizeBaseURL(baseURL),
		APIKey:  strings.TrimSpace(apiKey),
		HTTPClient: &http.Client{
			Transport: tr,
			Timeout:   0,
		},
	}
}

func normalizeBaseURL(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		return "https://api.openai.com/v1"
	}
	return u
}

// FetchModels queries GET <baseURL>/models and returns sorted model IDs.
func (c *Client) FetchModels(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	endpoint := c.BaseURL + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s", ExtractAPIError(resp.StatusCode, body))
	}

	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	seen := map[string]bool{}
	var ids []string
	for _, m := range parsed.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// Complete sends a streaming Chat Completions request and returns the full assistant reply.
func (c *Client) Complete(ctx context.Context, model string, msgs []Message, onDelta func(string)) (string, error) {
	if strings.TrimSpace(c.APIKey) == "" && !strings.Contains(c.BaseURL, "127.0.0.1") && !strings.Contains(c.BaseURL, "localhost") {
		return "", fmt.Errorf("未配置 API Key，请先在「大模型设置」中填入")
	}
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("请先在「大模型设置」中指定对话模型")
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   true,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return "", fmt.Errorf("%s", ExtractAPIError(resp.StatusCode, body))
	}

	// Support non-streaming JSON fallback if an endpoint ignores stream:true.
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "application/json") {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if err != nil {
			return "", err
		}
		var full struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &full); err != nil || len(full.Choices) == 0 {
			return "", fmt.Errorf("解析模型回复失败")
		}
		text := full.Choices[0].Message.Content
		if onDelta != nil && text != "" {
			onDelta(text)
		}
		return text, nil
	}

	var out strings.Builder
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
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil || len(chunk.Choices) == 0 {
			continue
		}
		if d := chunk.Choices[0].Delta.Content; d != "" {
			out.WriteString(d)
			if onDelta != nil {
				onDelta(d)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return out.String(), err
	}
	return out.String(), nil
}

// ExtractAPIError parses clean error text from JSON API error responses.
func ExtractAPIError(status int, body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed != "" {
		var nested struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Message string `json:"message"`
			Detail  string `json:"detail"`
		}
		if json.Unmarshal(body, &nested) == nil {
			if m := strings.TrimSpace(nested.Error.Message); m != "" {
				return m
			}
			if m := strings.TrimSpace(nested.Message); m != "" {
				return m
			}
			if m := strings.TrimSpace(nested.Detail); m != "" {
				return m
			}
		}
		var flat struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &flat) == nil {
			if m := strings.TrimSpace(flat.Error); m != "" {
				return m
			}
		}
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "<") {
			return trimmed
		}
	}
	switch status {
	case http.StatusUnauthorized:
		return "API Key 无效或未授权，请检查「大模型设置」"
	case http.StatusForbidden:
		return "当前 Key 无权调用该模型"
	case http.StatusTooManyRequests:
		return "请求频率或额度已达上限，请稍后再试"
	default:
		return fmt.Sprintf("请求失败（HTTP %d）", status)
	}
}
