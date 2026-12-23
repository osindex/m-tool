package opsagent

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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxMCPResponseBytes = 2 * 1024 * 1024 // cap any MCP response body to 2 MiB
	mcpProtocolVersion  = "2025-03-26"
)

// ServerInfo describes the connected MCP server returned by initialize.
type ServerInfo struct {
	Name            string
	Version         string
	ProtocolVersion string
	Endpoint        string
}

// ToolDef represents one MCP tool exposed by the connected server.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Category    string          `json:"-"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// CallResult captures the outcome of a single tools/call invocation.
type CallResult struct {
	ToolName  string
	IsError   bool
	ElapsedMs int64
	Text      string
	RawJSON   string
}

// RemoteServer represents one managed OpsDock Agent instance returned by list_servers.
type RemoteServer struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	AgentID      string  `json:"agent_id"`
	Host         string  `json:"host"`
	PublicIP     string  `json:"public_ip"`
	OS           string  `json:"os"`
	Arch         string  `json:"arch"`
	Group        string  `json:"group"`
	Online       bool    `json:"online"`
	LatencyMs    float64 `json:"latency_ms"`
	AgentVersion string  `json:"agent_version"`
	LastSeen     string  `json:"last_seen"`
}

// TargetKey returns the most reliable identifier to pass to exec_command.
func (s RemoteServer) TargetKey() any {
	if s.ID > 0 {
		return s.ID
	}
	if strings.TrimSpace(s.AgentID) != "" {
		return strings.TrimSpace(s.AgentID)
	}
	return strings.TrimSpace(s.Name)
}

// ExecResult represents the structured output of OpsDock's exec_command tool.
type ExecResult struct {
	Target    string
	Command   string
	OK        bool
	ExitCode  int
	Stdout    string
	Stderr    string
	Truncated bool
	ElapsedMs int64
	RawText   string
}

// NormalizeEndpoint converts a user-entered panel domain or MCP URL into a valid http(s) Streamable HTTP MCP endpoint.
func NormalizeEndpoint(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("请先填写 OpsDock 面板地址或 MCP 端点 URL")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("无效的地址: %s", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("仅支持 http:// 或 https:// 协议: %s", u.Scheme)
	}
	u.Fragment = ""
	if u.Path == "" || u.Path == "/" {
		u.Path = "/mcp"
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String(), nil
}

// Client is a pure-Go Streamable HTTP MCP JSON-RPC 2.0 client tailored for OpsDock Agent debugging
// and compatible with any standard Streamable HTTP MCP server.
type Client struct {
	endpoint  string
	token     string
	httpCli   *http.Client
	reqSeq    atomic.Int64
	mu        sync.RWMutex
	sessionID string
}

// NewClient creates a Streamable HTTP MCP client. proxyFunc may be nil for direct/env proxy behavior.
func NewClient(panelOrEndpoint, token string, proxyFunc func(*http.Request) (*url.URL, error)) (*Client, error) {
	ep, err := NormalizeEndpoint(panelOrEndpoint)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:                 proxyFunc,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 320 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Client{
		endpoint: ep,
		token:    strings.TrimSpace(token),
		httpCli: &http.Client{
			Transport: tr,
			Timeout:   330 * time.Second,
		},
	}, nil
}

// Endpoint returns the normalized MCP endpoint URL.
func (c *Client) Endpoint() string { return c.endpoint }

// Close releases idle HTTP connections.
func (c *Client) Close() {
	if c != nil && c.httpCli != nil {
		c.httpCli.CloseIdleConnections()
	}
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (c *Client) rpcCall(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqSeq.Add(1)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	c.mu.RLock()
	sid := c.sessionID
	c.mu.RUnlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if newSID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); newSID != "" {
		c.mu.Lock()
		c.sessionID = newSID
		c.mu.Unlock()
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("鉴权失败 (HTTP %d)：请检查 MCP Token 是否正确或服务端 MCP 开关是否已启用", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		if runes := []rune(snippet); len(runes) > 220 {
			snippet = string(runes[:220]) + "…"
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
	}

	jsonBytes := body
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		jsonBytes = extractLastSSEData(body)
	}
	var rpcResp rpcResponse
	if err := json.Unmarshal(jsonBytes, &rpcResp); err != nil {
		return nil, fmt.Errorf("解析 MCP 响应失败: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("MCP 错误 (%d): %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func (c *Client) sendNotification(ctx context.Context, method string) {
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	c.mu.RLock()
	sid := c.sessionID
	c.mu.RUnlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	if resp, err := c.httpCli.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}
}

func extractLastSSEData(raw []byte) []byte {
	var last []byte
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 16*1024), maxMCPResponseBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "data:") {
			d := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if d != "" && d != "[DONE]" {
				last = []byte(d)
			}
		}
	}
	if len(last) > 0 {
		return last
	}
	return raw
}

// Initialize performs the MCP initialize handshake and returns server metadata.
func (c *Client) Initialize(ctx context.Context) (ServerInfo, error) {
	resRaw, err := c.rpcCall(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "mcore-agent-debugger",
			"version": "1.0.0",
		},
	})
	if err != nil {
		return ServerInfo{}, err
	}
	var parsed struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	_ = json.Unmarshal(resRaw, &parsed)
	c.sendNotification(ctx, "notifications/initialized")
	return ServerInfo{
		Name:            parsed.ServerInfo.Name,
		Version:         parsed.ServerInfo.Version,
		ProtocolVersion: parsed.ProtocolVersion,
		Endpoint:        c.endpoint,
	}, nil
}

// ListTools fetches all tools registered on the connected MCP server.
func (c *Client) ListTools(ctx context.Context) ([]ToolDef, error) {
	resRaw, err := c.rpcCall(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Tools []ToolDef `json:"tools"`
	}
	if err := json.Unmarshal(resRaw, &parsed); err != nil {
		return nil, fmt.Errorf("解析工具列表失败: %w", err)
	}
	for i := range parsed.Tools {
		parsed.Tools[i].Category = inferToolCategory(parsed.Tools[i].Name)
	}
	return parsed.Tools, nil
}

// CallTool invokes an MCP tool with structured JSON arguments and returns the extracted text & raw JSON.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (CallResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	start := time.Now()
	resRaw, err := c.rpcCall(ctx, "tools/call", map[string]any{
		"name":      strings.TrimSpace(name),
		"arguments": args,
	})
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		return CallResult{ToolName: name, IsError: true, ElapsedMs: elapsed}, err
	}
	var parsed struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
	}
	_ = json.Unmarshal(resRaw, &parsed)

	var parts []string
	for _, block := range parsed.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		case "image":
			parts = append(parts, fmt.Sprintf("[image: %s]", block.MimeType))
		default:
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
	}
	prettyRaw := prettyJSON(resRaw)
	text := strings.Join(parts, "\n")
	if text == "" {
		text = prettyRaw
	}
	return CallResult{
		ToolName:  name,
		IsError:   parsed.IsError,
		ElapsedMs: elapsed,
		Text:      text,
		RawJSON:   prettyRaw,
	}, nil
}

// ListServers queries OpsDock's list_servers MCP tool and parses the managed Agent instances.
func (c *Client) ListServers(ctx context.Context) ([]RemoteServer, error) {
	res, err := c.CallTool(ctx, "list_servers", map[string]any{})
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, fmt.Errorf("%s", strings.TrimSpace(res.Text))
	}
	return parseRemoteServers(res.Text), nil
}

// ExecCommand invokes OpsDock's exec_command MCP tool against target and extracts stdout/stderr/exit code.
func (c *Client) ExecCommand(ctx context.Context, target any, command string, timeoutSec int) (ExecResult, error) {
	args := map[string]any{
		"target":  target,
		"command": command,
	}
	if timeoutSec > 0 {
		args["timeout_sec"] = timeoutSec
	}
	res, err := c.CallTool(ctx, "exec_command", args)
	out := ExecResult{
		Target:    fmt.Sprintf("%v", target),
		Command:   command,
		ElapsedMs: res.ElapsedMs,
		RawText:   res.Text,
		OK:        err == nil && !res.IsError,
	}
	if err != nil {
		out.Stderr = err.Error()
		return out, err
	}
	var m map[string]any
	if json.Unmarshal([]byte(res.Text), &m) == nil && m != nil {
		if v, ok := m["ok"].(bool); ok {
			out.OK = v && !res.IsError
		}
		out.ExitCode = asInt(m["exit_code"])
		out.Stdout, _ = m["stdout"].(string)
		out.Stderr, _ = m["stderr"].(string)
		if out.Stdout == "" {
			if s, ok := m["output"].(string); ok {
				out.Stdout = s
			}
		}
		if out.Stderr == "" {
			if s, ok := m["error"].(string); ok {
				out.Stderr = s
			}
		}
		if trunc, ok := m["truncated"].(bool); ok {
			out.Truncated = trunc
		}
		return out, nil
	}
	if res.IsError {
		out.Stderr = res.Text
	} else {
		out.Stdout = res.Text
	}
	return out, nil
}

func parseRemoteServers(text string) []RemoteServer {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return nil
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		var wrapper map[string]any
		if json.Unmarshal([]byte(raw), &wrapper) == nil && wrapper != nil {
			for _, k := range []string{"servers", "items", "data"} {
				if arr, ok := wrapper[k].([]any); ok {
					for _, elem := range arr {
						if m, ok := elem.(map[string]any); ok {
							items = append(items, m)
						}
					}
					break
				}
			}
		}
	}
	out := make([]RemoteServer, 0, len(items))
	for _, m := range items {
		srv := RemoteServer{
			ID:           int64(asInt(m["id"])),
			Name:         firstStr(m, "name", "hostname"),
			AgentID:      firstStr(m, "agent_id"),
			Host:         firstStr(m, "host", "ip"),
			PublicIP:     firstStr(m, "public_ip", "egress_ip", "host"),
			OS:           firstStr(m, "os_name", "os", "platform"),
			Arch:         firstStr(m, "arch"),
			Group:        firstStr(m, "group_name", "group"),
			AgentVersion: firstStr(m, "agent_version", "version"),
			LastSeen:     firstStr(m, "agent_last_seen_str", "last_seen"),
		}
		if b, ok := m["online"].(bool); ok {
			srv.Online = b
		} else if st := strings.ToLower(firstStr(m, "agent_status", "status")); st == "online" || st == "connected" {
			srv.Online = true
		}
		if lat, ok := m["latency_ms"].(float64); ok {
			srv.LatencyMs = lat
		} else if lat, ok := m["rtt_ms"].(float64); ok {
			srv.LatencyMs = lat
		}
		if srv.Name == "" {
			srv.Name = srv.AgentID
		}
		out = append(out, srv)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}

func inferToolCategory(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(low, "server") || strings.Contains(low, "exec") || strings.Contains(low, "agent") || strings.Contains(low, "group") || strings.Contains(low, "latency") || strings.Contains(low, "desktop"):
		return "server"
	case strings.Contains(low, "file") || strings.Contains(low, "dir"):
		return "file"
	case strings.Contains(low, "container") || strings.Contains(low, "pod") || strings.Contains(low, "image") || strings.Contains(low, "compose") || strings.Contains(low, "quadlet"):
		return "container"
	case strings.Contains(low, "site") || strings.Contains(low, "website") || strings.Contains(low, "ssl") || strings.Contains(low, "cert") || strings.Contains(low, "nginx"):
		return "website"
	case strings.Contains(low, "domain") || strings.Contains(low, "route"):
		return "domain"
	case strings.Contains(low, "sk5") || strings.Contains(low, "proxy"):
		return "sk5"
	case strings.Contains(low, "host") || strings.Contains(low, "log") || strings.Contains(low, "process") || strings.Contains(low, "overview"):
		return "monitor"
	case strings.Contains(low, "backup"):
		return "backup"
	default:
		return "other"
	}
}

// ToolCategoryLabel returns a concise Chinese category label for UI filter pills.
func ToolCategoryLabel(cat string) string {
	switch cat {
	case "all":
		return "全部"
	case "server":
		return "实例与命令"
	case "file":
		return "文件"
	case "container":
		return "容器"
	case "website":
		return "网站/SSL"
	case "domain":
		return "转发"
	case "sk5":
		return "SK5"
	case "monitor":
		return "监控日志"
	case "backup":
		return "备份"
	default:
		return "其他"
	}
}

// BuildDefaultArgsJSON generates a valid, editable JSON arguments template from a tool's inputSchema.
func BuildDefaultArgsJSON(schema json.RawMessage) string {
	if len(bytes.TrimSpace(schema)) == 0 {
		return "{}"
	}
	var root struct {
		Properties map[string]struct {
			Type    any   `json:"type"`
			Enum    []any `json:"enum"`
			Default any   `json:"default"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schema, &root); err != nil || len(root.Properties) == 0 {
		return "{}"
	}
	reqSet := map[string]bool{}
	for _, r := range root.Required {
		reqSet[r] = true
	}
	out := map[string]any{}
	for k, prop := range root.Properties {
		if len(reqSet) > 0 && !reqSet[k] {
			continue
		}
		if prop.Default != nil {
			out[k] = prop.Default
			continue
		}
		if len(prop.Enum) > 0 {
			out[k] = prop.Enum[0]
			continue
		}
		typ := ""
		switch t := prop.Type.(type) {
		case string:
			typ = t
		case []any:
			if len(t) > 0 {
				typ, _ = t[0].(string)
			}
		}
		switch typ {
		case "integer", "number":
			out[k] = 0
		case "boolean":
			out[k] = false
		case "array":
			out[k] = []any{}
		case "object":
			out[k] = map[string]any{}
		default:
			out[k] = ""
		}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}

func prettyJSON(raw []byte) string {
	var buf bytes.Buffer
	if json.Indent(&buf, bytes.TrimSpace(raw), "", "  ") == nil {
		return buf.String()
	}
	return strings.TrimSpace(string(raw))
}

// MaskToken hides the middle of an MCP token for safe UI display.
func MaskToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return "<YOUR_MCP_TOKEN>"
	}
	if len(tok) <= 12 {
		return "••••••••"
	}
	return tok[:8] + "••••••••" + tok[len(tok)-4:]
}

// BuildClientSnippet renders ready-to-paste client MCP configuration snippets (Antigravity / Cursor / Claude / curl).
func BuildClientSnippet(clientKind, panelOrEndpoint, token string, revealToken bool) string {
	ep, err := NormalizeEndpoint(panelOrEndpoint)
	if err != nil {
		ep = "https://ops.example.com/mcp"
	}
	tokVal := MaskToken(token)
	if revealToken && strings.TrimSpace(token) != "" {
		tokVal = strings.TrimSpace(token)
	}
	switch strings.ToLower(strings.TrimSpace(clientKind)) {
	case "curl":
		return fmt.Sprintf(`curl -sS -X POST %q \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer %s" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'`, ep, tokVal)
	case "claude":
		obj := map[string]any{
			"mcpServers": map[string]any{
				"opsdock": map[string]any{
					"type": "http",
					"url":  ep,
					"headers": map[string]string{
						"Authorization": "Bearer " + tokVal,
					},
				},
			},
		}
		b, _ := json.MarshalIndent(obj, "", "  ")
		return string(b)
	default: // antigravity, cursor
		obj := map[string]any{
			"mcpServers": map[string]any{
				"opsdock": map[string]any{
					"url": ep,
					"headers": map[string]string{
						"Authorization": "Bearer " + tokVal,
					},
				},
			},
		}
		b, _ := json.MarshalIndent(obj, "", "  ")
		return string(b)
	}
}
