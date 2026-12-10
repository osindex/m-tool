package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MCoreNode matches MCore's plugin parse output schema.
type MCoreNode struct {
	Name     string `json:"name"`
	Region   string `json:"region,omitempty"`
	ISP      string `json:"isp,omitempty"`
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Method   string `json:"method,omitempty"`
}

// ParsedProxy holds display metadata plus the Mihomo proxy definition (either structured map or raw YAML block).
type ParsedProxy struct {
	Node      MCoreNode
	MihomoObj map[string]any // used for JSON & URI sources
	RawYAML   string         // used for YAML sources so nested opts stay 100% lossless
}

func parseSourceFile(path string) ([]ParsedProxy, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	ext := strings.ToLower(filepath.Ext(path))

	switch ext {
	case ".json":
		items, err := parseClashJSON(raw)
		if err != nil {
			return nil, "", err
		}
		return items, "mihomo:json", nil
	case ".yaml", ".yml":
		items, err := parseClashYAML(raw)
		if err != nil {
			return nil, "", err
		}
		return items, "mihomo:yaml", nil
	default:
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			if items, err := parseClashJSON(trimmed); err == nil && len(items) > 0 {
				return items, "mihomo:json", nil
			}
		}
		items, err := parseURIList(string(raw))
		if err != nil {
			return nil, "", err
		}
		return items, "mihomo:uri", nil
	}
}

func parseClashJSON(raw []byte) ([]ParsedProxy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("JSON 文件为空")
	}

	var objs []map[string]any
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &objs); err != nil {
			return nil, fmt.Errorf("JSON 数组解析失败: %w", err)
		}
	case '{':
		var root map[string]any
		if err := json.Unmarshal(trimmed, &root); err != nil {
			return nil, fmt.Errorf("JSON 对象解析失败: %w", err)
		}
		for _, key := range []string{"proxies", "nodes", "servers"} {
			if arr, ok := root[key].([]any); ok && len(arr) > 0 {
				for _, el := range arr {
					if m, ok := el.(map[string]any); ok {
						objs = append(objs, m)
					}
				}
				break
			}
		}
		if len(objs) == 0 && (strVal(root["server"]) != "" || strVal(root["host"]) != "") && intVal(root["port"]) > 0 {
			objs = append(objs, root)
		}
	default:
		return nil, fmt.Errorf("非 JSON 格式")
	}

	seen := map[string]int{}
	out := make([]ParsedProxy, 0, len(objs))
	for _, m := range objs {
		p, ok := mihomoMapToParsedProxy(m, seen)
		if ok {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未在 JSON 中找到可用的 Mihomo 代理节点")
	}
	return out, nil
}

func mihomoMapToParsedProxy(src map[string]any, seen map[string]int) (ParsedProxy, bool) {
	// Shallow clone so we can normalize name/server/type safely without mutating caller map.
	m := make(map[string]any, len(src))
	for k, v := range src {
		m[k] = v
	}
	proto := strings.ToLower(strings.TrimSpace(strVal(m["type"])))
	if proto == "" {
		proto = strings.ToLower(strings.TrimSpace(strVal(m["protocol"])))
		if proto != "" {
			m["type"] = proto
		}
	}
	if !isMihomoProtocol(proto) {
		return ParsedProxy{}, false
	}
	host := strings.TrimSpace(strVal(m["server"]))
	if host == "" {
		host = strings.TrimSpace(strVal(m["host"]))
		if host != "" {
			m["server"] = host
		}
	}
	port := intVal(m["port"])
	if host == "" || port <= 0 || port > 65535 {
		return ParsedProxy{}, false
	}
	m["port"] = port

	name := strings.TrimSpace(strVal(m["name"]))
	if name == "" {
		name = fmt.Sprintf("%s-%s:%d", strings.ToUpper(proto), host, port)
	}
	name = uniqueName(name, seen)
	m["name"] = name

	if ro, ok := m["reality-opts"].(map[string]any); ok {
		if _, set := ro["support-x25519mlkem768"]; !set {
			roCopy := make(map[string]any, len(ro)+1)
			for k, v := range ro {
				roCopy[k] = v
			}
			roCopy["support-x25519mlkem768"] = true
			m["reality-opts"] = roCopy
		}
	}

	method := describeMihomoMethod(proto, m)
	return ParsedProxy{
		Node: MCoreNode{
			Name:     name,
			Protocol: proto,
			Host:     host,
			Port:     port,
			Method:   method,
		},
		MihomoObj: m,
	}, true
}

func describeMihomoMethod(proto string, m map[string]any) string {
	var parts []string
	if netType := strings.ToLower(strings.TrimSpace(strVal(m["network"]))); netType != "" {
		parts = append(parts, netType)
	}
	if cipher := strings.TrimSpace(strVal(m["cipher"])); cipher != "" {
		parts = append(parts, cipher)
	}
	if _, hasReality := m["reality-opts"]; hasReality {
		parts = append(parts, "reality")
	} else if boolVal(m["tls"]) || strings.EqualFold(strVal(m["security"]), "tls") {
		parts = append(parts, "tls")
	}
	if flow := strings.TrimSpace(strVal(m["flow"])); flow != "" {
		if strings.Contains(strings.ToLower(flow), "vision") {
			parts = append(parts, "vision")
		} else {
			parts = append(parts, flow)
		}
	}
	if len(parts) == 0 {
		return proto
	}
	return strings.Join(parts, "+")
}

func isMihomoProtocol(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "vless", "vmess", "trojan", "ss", "shadowsocks", "ssr",
		"hysteria", "hysteria2", "tuic", "wireguard", "socks5", "http", "https",
		"snell", "anytls", "mieru", "ssh":
		return true
	default:
		return false
	}
}

// parseClashYAML extracts each entry under top-level `proxies:` preserving its raw YAML block
// so nested fields (reality-opts, ws-opts, grpc-opts, headers, etc.) stay 100% lossless.
func parseClashYAML(raw []byte) ([]ParsedProxy, error) {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	inProxies := false
	var blocks [][]string
	var cur []string
	itemIndent := -1

	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, cur)
			cur = nil
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent == 0 {
			flush()
			inProxies = strings.HasPrefix(trimmed, "proxies:")
			itemIndent = -1
			continue
		}
		if !inProxies {
			continue
		}
		isListStart := strings.HasPrefix(trimmed, "- ") || trimmed == "-"
		if isListStart && (itemIndent < 0 || indent <= itemIndent) {
			flush()
			itemIndent = indent
			cur = []string{line}
			continue
		}
		if len(cur) > 0 {
			cur = append(cur, line)
		}
	}
	flush()

	seen := map[string]int{}
	out := make([]ParsedProxy, 0, len(blocks))
	for _, blk := range blocks {
		p, ok := yamlBlockToParsedProxy(blk, seen)
		if ok {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未在 YAML 中找到可用的 Clash/Mihomo 代理节点")
	}
	return out, nil
}

func yamlBlockToParsedProxy(blk []string, seen map[string]int) (ParsedProxy, bool) {
	meta := map[string]string{}
	hasReality := false
	first := strings.TrimSpace(blk[0])

	if strings.HasPrefix(first, "-") && strings.Contains(first, "{") && strings.Contains(first, "}") {
		start := strings.IndexByte(first, '{')
		end := strings.LastIndexByte(first, '}')
		if start >= 0 && end > start {
			for _, part := range splitFlowPairs(first[start+1 : end]) {
				k, v, ok := splitKV(part)
				if ok {
					meta[k] = v
					if k == "reality-opts" || k == "public-key" {
						hasReality = true
					}
				}
			}
		}
	} else {
		for i, line := range blk {
			t := strings.TrimSpace(line)
			if i == 0 {
				t = strings.TrimSpace(strings.TrimPrefix(t, "-"))
			}
			k, v, ok := splitKV(t)
			if !ok {
				continue
			}
			if k == "reality-opts" || k == "public-key" {
				hasReality = true
			}
			if _, exists := meta[k]; !exists {
				meta[k] = v
			}
		}
	}

	proto := strings.ToLower(strings.TrimSpace(meta["type"]))
	if !isMihomoProtocol(proto) {
		return ParsedProxy{}, false
	}
	host := strings.TrimSpace(meta["server"])
	port, _ := strconv.Atoi(strings.TrimSpace(meta["port"]))
	if host == "" || port <= 0 || port > 65535 {
		return ParsedProxy{}, false
	}
	name := strings.TrimSpace(meta["name"])
	if name == "" {
		name = fmt.Sprintf("%s-%s:%d", strings.ToUpper(proto), host, port)
	}
	name = uniqueName(name, seen)

	var parts []string
	if netType := strings.ToLower(strings.TrimSpace(meta["network"])); netType != "" {
		parts = append(parts, netType)
	}
	if cipher := strings.TrimSpace(meta["cipher"]); cipher != "" {
		parts = append(parts, cipher)
	}
	if hasReality {
		parts = append(parts, "reality")
	} else if strings.EqualFold(meta["tls"], "true") {
		parts = append(parts, "tls")
	}
	if flow := strings.TrimSpace(meta["flow"]); flow != "" {
		if strings.Contains(strings.ToLower(flow), "vision") {
			parts = append(parts, "vision")
		} else {
			parts = append(parts, flow)
		}
	}
	method := strings.Join(parts, "+")
	if method == "" {
		method = proto
	}

	// Re-indent block cleanly under `proxies:` (2 spaces for `- `, preserving relative sub-indents).
	baseIndent := len(blk[0]) - len(strings.TrimLeft(blk[0], " \t"))
	var sb strings.Builder
	for _, line := range blk {
		rel := len(line) - len(strings.TrimLeft(line, " \t")) - baseIndent
		if rel < 0 {
			rel = 0
		}
		sb.WriteString("  ")
		sb.WriteString(strings.Repeat(" ", rel))
		sb.WriteString(strings.TrimLeft(line, " \t"))
		sb.WriteByte('\n')
	}

	return ParsedProxy{
		Node: MCoreNode{
			Name:     name,
			Protocol: proto,
			Host:     host,
			Port:     port,
			Method:   method,
		},
		RawYAML: sb.String(),
	}, true
}

func parseURIList(text string) ([]ParsedProxy, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, fmt.Errorf("文件内容为空")
	}
	if !strings.Contains(trimmed, "://") {
		if dec, ok := decodeBase64Sub(trimmed); ok && strings.Contains(dec, "://") {
			trimmed = dec
		}
	}

	seen := map[string]int{}
	var out []ParsedProxy
	sc := bufio.NewScanner(strings.NewReader(trimmed))
	sc.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		m, err := parseSingleURI(line)
		if err != nil {
			continue
		}
		if p, ok := mihomoMapToParsedProxy(m, seen); ok {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未识别到支持的代理链接（支持 vless://、vmess://、trojan://、hysteria2://、tuic://、ss://、socks5://、http://）")
	}
	return out, nil
}

func parseSingleURI(raw string) (map[string]any, error) {
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "vless://"):
		return parseVLESS(raw)
	case strings.HasPrefix(lower, "trojan://"):
		return parseTrojan(raw)
	case strings.HasPrefix(lower, "vmess://"):
		return parseVMess(raw)
	case strings.HasPrefix(lower, "hysteria2://"), strings.HasPrefix(lower, "hy2://"):
		return parseHysteria2(raw)
	case strings.HasPrefix(lower, "tuic://"):
		return parseTUIC(raw)
	case strings.HasPrefix(lower, "ss://"):
		return parseSS(raw)
	case strings.HasPrefix(lower, "socks5://"), strings.HasPrefix(lower, "socks://"),
		strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return parseSimpleURL(raw)
	default:
		return nil, fmt.Errorf("不支持的 URI 协议")
	}
}

func parseVLESS(raw string) (map[string]any, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return nil, fmt.Errorf("无效 VLESS URI")
	}
	uuid := strings.TrimSpace(u.User.Username())
	host := strings.TrimSpace(u.Hostname())
	port := parsePortOr(u.Port(), 443)
	if uuid == "" || host == "" || port <= 0 {
		return nil, fmt.Errorf("VLESS 缺少必要字段")
	}
	q := u.Query()
	netType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if netType == "" {
		netType = "tcp"
	}
	sec := strings.ToLower(strings.TrimSpace(q.Get("security")))
	if sec == "" && port == 443 {
		sec = "tls"
	}

	m := map[string]any{
		"name":    unescapeFrag(u.Fragment, fmt.Sprintf("VLESS-%s:%d", host, port)),
		"type":    "vless",
		"server":  host,
		"port":    port,
		"uuid":    uuid,
		"network": netType,
		"udp":     true,
	}
	if enc := strings.TrimSpace(q.Get("encryption")); enc != "" {
		m["encryption"] = enc
	}
	if flow := strings.TrimSpace(q.Get("flow")); flow != "" {
		m["flow"] = flow
		m["packet-encoding"] = "xudp"
	}
	if pe := strings.TrimSpace(q.Get("packetEncoding")); pe != "" {
		m["packet-encoding"] = pe
	}
	if fp := strings.TrimSpace(q.Get("fp")); fp != "" {
		m["client-fingerprint"] = fp
	}
	sni := firstNonEmpty(q.Get("sni"), q.Get("peer"))
	if sni != "" {
		m["servername"] = sni
	}
	if alpn := strings.TrimSpace(q.Get("alpn")); alpn != "" {
		var list []string
		for _, a := range strings.Split(alpn, ",") {
			if a = strings.TrimSpace(a); a != "" {
				list = append(list, a)
			}
		}
		if len(list) > 0 {
			m["alpn"] = list
		}
	}
	if isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")) {
		m["skip-cert-verify"] = true
	}

	switch sec {
	case "reality":
		m["tls"] = true
		if _, ok := m["client-fingerprint"]; !ok {
			m["client-fingerprint"] = "chrome"
		}
		ro := map[string]any{
			"support-x25519mlkem768": true,
		}
		if pbk := strings.TrimSpace(q.Get("pbk")); pbk != "" {
			ro["public-key"] = pbk
		}
		if sid := strings.TrimSpace(q.Get("sid")); sid != "" {
			ro["short-id"] = sid
		}
		m["reality-opts"] = ro
	case "tls", "xtls":
		m["tls"] = true
	default:
		m["tls"] = false
	}

	applyTransportOpts(m, netType, q)
	return m, nil
}

func parseTrojan(raw string) (map[string]any, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return nil, fmt.Errorf("无效 Trojan URI")
	}
	pass := u.User.Username()
	host := strings.TrimSpace(u.Hostname())
	port := parsePortOr(u.Port(), 443)
	if pass == "" || host == "" || port <= 0 {
		return nil, fmt.Errorf("Trojan 缺少必要字段")
	}
	q := u.Query()
	netType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if netType == "" {
		netType = "tcp"
	}
	m := map[string]any{
		"name":     unescapeFrag(u.Fragment, fmt.Sprintf("Trojan-%s:%d", host, port)),
		"type":     "trojan",
		"server":   host,
		"port":     port,
		"password": pass,
		"network":  netType,
		"udp":      true,
	}
	if sni := firstNonEmpty(q.Get("sni"), q.Get("peer")); sni != "" {
		m["sni"] = sni
	}
	if fp := strings.TrimSpace(q.Get("fp")); fp != "" {
		m["client-fingerprint"] = fp
	}
	if isTruthy(q.Get("allowInsecure")) || isTruthy(q.Get("insecure")) {
		m["skip-cert-verify"] = true
	}
	applyTransportOpts(m, netType, q)
	return m, nil
}

func parseVMess(raw string) (map[string]any, error) {
	payload := strings.TrimSpace(strings.TrimPrefix(raw, "vmess://"))
	dec, ok := decodeBase64Flexible(payload)
	if !ok {
		return nil, fmt.Errorf("无效 VMess Base64")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(dec), &obj); err != nil {
		return nil, err
	}
	host := strings.TrimSpace(strVal(obj["add"]))
	port := intVal(obj["port"])
	uuid := strings.TrimSpace(strVal(obj["id"]))
	if host == "" || port <= 0 || uuid == "" {
		return nil, fmt.Errorf("VMess 缺少必要字段")
	}
	netType := strings.ToLower(strings.TrimSpace(strVal(obj["net"])))
	if netType == "" {
		netType = "tcp"
	}
	cipher := strings.TrimSpace(strVal(obj["scy"]))
	if cipher == "" {
		cipher = "auto"
	}
	m := map[string]any{
		"name":    firstNonEmpty(strVal(obj["ps"]), fmt.Sprintf("VMess-%s:%d", host, port)),
		"type":    "vmess",
		"server":  host,
		"port":    port,
		"uuid":    uuid,
		"alterId": intVal(obj["aid"]),
		"cipher":  cipher,
		"network": netType,
		"udp":     true,
		"tls":     strings.EqualFold(strVal(obj["tls"]), "tls"),
	}
	if sni := firstNonEmpty(strVal(obj["sni"]), strVal(obj["host"])); sni != "" {
		m["servername"] = sni
	}
	if fp := strings.TrimSpace(strVal(obj["fp"])); fp != "" {
		m["client-fingerprint"] = fp
	}
	if netType == "ws" {
		wsOpts := map[string]any{}
		if p := strings.TrimSpace(strVal(obj["path"])); p != "" {
			wsOpts["path"] = p
		}
		if h := strings.TrimSpace(strVal(obj["host"])); h != "" {
			wsOpts["headers"] = map[string]any{"Host": h}
		}
		if len(wsOpts) > 0 {
			m["ws-opts"] = wsOpts
		}
	} else if netType == "grpc" {
		if p := strings.TrimSpace(strVal(obj["path"])); p != "" {
			m["grpc-opts"] = map[string]any{"grpc-service-name": p}
		}
	}
	return m, nil
}

func parseHysteria2(raw string) (map[string]any, error) {
	norm := raw
	if strings.HasPrefix(strings.ToLower(norm), "hy2://") {
		norm = "hysteria2://" + norm[6:]
	}
	u, err := url.Parse(norm)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(u.Hostname())
	port := parsePortOr(u.Port(), 443)
	if host == "" || port <= 0 {
		return nil, fmt.Errorf("Hysteria2 缺少主机或端口")
	}
	pass := ""
	if u.User != nil {
		pass = u.User.String()
	}
	q := u.Query()
	m := map[string]any{
		"name":     unescapeFrag(u.Fragment, fmt.Sprintf("HY2-%s:%d", host, port)),
		"type":     "hysteria2",
		"server":   host,
		"port":     port,
		"password": pass,
	}
	if sni := strings.TrimSpace(q.Get("sni")); sni != "" {
		m["sni"] = sni
	}
	if isTruthy(q.Get("insecure")) || isTruthy(q.Get("allowInsecure")) {
		m["skip-cert-verify"] = true
	}
	if obfs := strings.TrimSpace(q.Get("obfs")); obfs != "" {
		m["obfs"] = obfs
		if op := strings.TrimSpace(q.Get("obfs-password")); op != "" {
			m["obfs-password"] = op
		}
	}
	return m, nil
}

func parseTUIC(raw string) (map[string]any, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return nil, fmt.Errorf("无效 TUIC URI")
	}
	host := strings.TrimSpace(u.Hostname())
	port := parsePortOr(u.Port(), 443)
	uuid := u.User.Username()
	pass, _ := u.User.Password()
	if host == "" || port <= 0 || uuid == "" {
		return nil, fmt.Errorf("TUIC 缺少必要字段")
	}
	q := u.Query()
	m := map[string]any{
		"name":     unescapeFrag(u.Fragment, fmt.Sprintf("TUIC-%s:%d", host, port)),
		"type":     "tuic",
		"server":   host,
		"port":     port,
		"uuid":     uuid,
		"password": pass,
	}
	if sni := strings.TrimSpace(q.Get("sni")); sni != "" {
		m["sni"] = sni
	}
	if cc := strings.TrimSpace(q.Get("congestion_control")); cc != "" {
		m["congestion-controller"] = cc
	}
	if isTruthy(q.Get("allow_insecure")) || isTruthy(q.Get("insecure")) {
		m["skip-cert-verify"] = true
	}
	return m, nil
}

func parseSS(raw string) (map[string]any, error) {
	body := strings.TrimSpace(raw[5:])
	frag := ""
	if idx := strings.IndexByte(body, '#'); idx >= 0 {
		frag = body[idx+1:]
		body = body[:idx]
	}
	if idx := strings.IndexByte(body, '?'); idx >= 0 {
		body = body[:idx]
	}
	if !strings.Contains(body, "@") {
		if dec, ok := decodeBase64Flexible(body); ok && strings.Contains(dec, "@") {
			body = dec
		}
	}
	at := strings.LastIndexByte(body, '@')
	if at <= 0 {
		return nil, fmt.Errorf("无效 SS URI")
	}
	userinfo := body[:at]
	hostport := body[at+1:]
	if !strings.Contains(userinfo, ":") {
		if dec, ok := decodeBase64Flexible(userinfo); ok {
			userinfo = dec
		}
	}
	method, pass, ok := strings.Cut(userinfo, ":")
	if !ok || method == "" {
		return nil, fmt.Errorf("SS 缺少加密方式")
	}
	u, err := url.Parse("ss://" + hostport)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(u.Hostname())
	port := parsePortOr(u.Port(), 0)
	if host == "" || port <= 0 {
		return nil, fmt.Errorf("SS 缺少主机或端口")
	}
	return map[string]any{
		"name":     unescapeFrag(frag, fmt.Sprintf("SS-%s:%d", host, port)),
		"type":     "ss",
		"server":   host,
		"port":     port,
		"cipher":   method,
		"password": pass,
		"udp":      true,
	}, nil
}

func parseSimpleURL(raw string) (map[string]any, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	proto := strings.ToLower(u.Scheme)
	if proto == "socks" {
		proto = "socks5"
	}
	host := strings.TrimSpace(u.Hostname())
	defPort := 8080
	switch proto {
	case "socks5":
		defPort = 1080
	case "https":
		defPort = 443
	}
	port := parsePortOr(u.Port(), defPort)
	if host == "" || port <= 0 {
		return nil, fmt.Errorf("缺少主机或端口")
	}
	m := map[string]any{
		"name":   unescapeFrag(u.Fragment, fmt.Sprintf("%s-%s:%d", strings.ToUpper(proto), host, port)),
		"type":   proto,
		"server": host,
		"port":   port,
	}
	if proto == "https" {
		m["type"] = "http"
		m["tls"] = true
	}
	if u.User != nil {
		if user := u.User.Username(); user != "" {
			m["username"] = user
		}
		if pass, ok := u.User.Password(); ok && pass != "" {
			m["password"] = pass
		}
	}
	return m, nil
}

func applyTransportOpts(m map[string]any, netType string, q url.Values) {
	switch netType {
	case "ws":
		wsOpts := map[string]any{}
		if p := strings.TrimSpace(q.Get("path")); p != "" {
			wsOpts["path"] = p
		}
		if h := strings.TrimSpace(q.Get("host")); h != "" {
			wsOpts["headers"] = map[string]any{"Host": h}
		}
		if len(wsOpts) > 0 {
			m["ws-opts"] = wsOpts
		}
	case "grpc":
		if sn := firstNonEmpty(q.Get("serviceName"), q.Get("path")); sn != "" {
			m["grpc-opts"] = map[string]any{"grpc-service-name": sn}
		}
	case "h2":
		h2Opts := map[string]any{}
		if p := strings.TrimSpace(q.Get("path")); p != "" {
			h2Opts["path"] = p
		}
		if h := strings.TrimSpace(q.Get("host")); h != "" {
			h2Opts["host"] = []string{h}
		}
		if len(h2Opts) > 0 {
			m["h2-opts"] = h2Opts
		}
	}
}

func parsePortOr(s string, def int) int {
	if strings.TrimSpace(s) == "" {
		return def
	}
	p, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || p <= 0 || p > 65535 {
		return 0
	}
	return p
}

func unescapeFrag(frag, fallback string) string {
	frag = strings.TrimSpace(frag)
	if frag == "" {
		return fallback
	}
	if u, err := url.QueryUnescape(frag); err == nil && strings.TrimSpace(u) != "" {
		return strings.TrimSpace(u)
	}
	return frag
}

func uniqueName(name string, seen map[string]int) string {
	seen[name]++
	if seen[name] > 1 {
		return fmt.Sprintf("%s #%d", name, seen[name])
	}
	return name
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func isTruthy(v string) bool {
	return v == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
}

func strVal(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return x.String()
	default:
		return ""
	}
}

func intVal(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}

func boolVal(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return isTruthy(x)
	default:
		return false
	}
}

func decodeBase64Sub(s string) (string, bool) {
	compact := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if len(compact) < 12 {
		return "", false
	}
	return decodeBase64Flexible(compact)
}

func decodeBase64Flexible(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) > 0 {
			return string(b), true
		}
	}
	return "", false
}

func splitKV(s string) (string, string, bool) {
	idx := strings.IndexByte(s, ':')
	if idx <= 0 {
		return "", "", false
	}
	k := strings.ToLower(strings.TrimSpace(s[:idx]))
	v := strings.TrimSpace(s[idx+1:])
	v = strings.Trim(v, `"'`)
	return k, v, true
}

func splitFlowPairs(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	depth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
			cur.WriteByte(ch)
		case '{', '[':
			depth++
			cur.WriteByte(ch)
		case '}', ']':
			if depth > 0 {
				depth--
			}
			cur.WriteByte(ch)
		case ',':
			if depth == 0 {
				out = append(out, cur.String())
				cur.Reset()
				continue
			}
			cur.WriteByte(ch)
		default:
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
