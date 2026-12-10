package proxy

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Node represents a selectable proxy server using open standard protocols
// (VLESS, Shadowsocks SIP002/legacy, SOCKS5, HTTP/HTTPS) or metadata supplied by an external plugin.
type Node struct {
	Name          string `json:"name"`
	Region        string `json:"region,omitempty"`
	ISP           string `json:"isp,omitempty"`
	Protocol      string `json:"protocol"` // "vless", "ss", "socks5", "http", "https", or plugin label
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Method        string `json:"method,omitempty"`
	Password      string `json:"password,omitempty"`
	Username      string `json:"username,omitempty"`
	UUID          string `json:"uuid,omitempty"`
	Security      string `json:"security,omitempty"`       // "none" | "tls"
	SNI           string `json:"sni,omitempty"`            // TLS ServerName
	AllowInsecure bool   `json:"allow_insecure,omitempty"` // skip TLS cert verify when requested
	Network       string `json:"network,omitempty"`        // "tcp" | "ws"
	WSPath        string `json:"ws_path,omitempty"`
	WSHost        string `json:"ws_host,omitempty"`
}

// Addr returns host:port formatted for dialing.
func (n Node) Addr() string {
	return net.JoinHostPort(n.Host, strconv.Itoa(n.Port))
}

// ProtocolBadge returns a short uppercase protocol tag for UI display.
func (n Node) ProtocolBadge() string {
	p := strings.ToUpper(strings.TrimSpace(n.Protocol))
	if p == "" {
		return "PROXY"
	}
	return p
}

// IsStandardProtocol reports whether protocol is natively handled by MCore's built-in engine.
func IsStandardProtocol(proto string) bool {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "vless", "ss", "shadowsocks", "socks5", "socks", "http", "https":
		return true
	default:
		return false
	}
}

// NormalizeStandardProtocol canonicalizes built-in protocol names.
func NormalizeStandardProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "vless":
		return "vless"
	case "ss", "shadowsocks":
		return "ss"
	case "socks5", "socks":
		return "socks5"
	case "http":
		return "http"
	case "https":
		return "https"
	default:
		return strings.ToLower(strings.TrimSpace(proto))
	}
}

// IsSupportedStandardCipher reports whether a Shadowsocks cipher is supported by MCore's built-in RFC engine.
func IsSupportedStandardCipher(method string) bool {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm",
		"chacha20-ietf-poly1305", "xchacha20-ietf-poly1305",
		"aes-128-cfb", "aes-192-cfb", "aes-256-cfb":
		return true
	default:
		return false
	}
}

// LoadStandardFile parses standard open-protocol proxy files:
//   - .txt / .uri / .list / .sub / .conf : ss://, socks5://, http://, https:// lines (or base64 subscription)
//   - .json : standard JSON array or {"proxies":[...]} / {"nodes":[...]}
//   - .yaml / .yml : Clash/Mihomo style proxies: list (ss, socks5, http)
func LoadStandardFile(path string) ([]Node, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) // strip UTF-8 BOM
	ext := strings.ToLower(filepath.Ext(path))

	switch ext {
	case ".json":
		nodes, err := parseStandardJSON(raw)
		if err != nil {
			return nil, "", err
		}
		return nodes, "json", nil
	case ".yaml", ".yml":
		nodes, err := parseClashYAML(raw)
		if err != nil {
			return nil, "", err
		}
		return nodes, "yaml", nil
	default:
		nodes, err := parseStandardURIList(string(raw))
		if err != nil {
			return nil, "", err
		}
		return nodes, "uri", nil
	}
}

func parseStandardURIList(text string) ([]Node, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, fmt.Errorf("文件内容为空")
	}

	// Support base64-encoded subscription payloads when no scheme prefix is visible.
	if !strings.Contains(trimmed, "://") {
		if decoded, ok := tryDecodeBase64Subscription(trimmed); ok && strings.Contains(decoded, "://") {
			trimmed = decoded
		}
	}

	var nodes []Node
	seen := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(trimmed))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		n, err := ParseStandardURI(line)
		if err != nil {
			continue
		}
		n.Name = ensureUniqueNodeName(n.Name, n.Addr(), seen)
		nodes = append(nodes, n)
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("未识别到标准代理 URI（支持 vless://、ss://、socks5://、http://、https://）")
	}
	return nodes, nil
}

// ParseStandardURI parses a single vless://, ss://, socks5://, http://, or https:// URI.
func ParseStandardURI(raw string) (Node, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Node{}, fmt.Errorf("空代理地址")
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "vless://"):
		return parseVLESSURI(raw)
	case strings.HasPrefix(lower, "ss://"):
		return parseShadowsocksURI(raw)
	case strings.HasPrefix(lower, "socks5://"), strings.HasPrefix(lower, "socks://"),
		strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return parseURLProxyURI(raw)
	default:
		return Node{}, fmt.Errorf("不支持的协议前缀")
	}
}

// parseVLESSURI parses standard XTLS VLESS URI:
// vless://<uuid>@<host>:<port>?security=tls|none&sni=<sni>&type=tcp|ws&path=<path>&host=<wsHost>&allowInsecure=0|1#<name>
func parseVLESSURI(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, fmt.Errorf("无效的 VLESS URI: %w", err)
	}
	if u.User == nil {
		return Node{}, fmt.Errorf("VLESS URI 缺少 UUID")
	}
	uuidStr := strings.TrimSpace(u.User.Username())
	if _, err := ParseUUIDBytes(uuidStr); err != nil {
		return Node{}, err
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return Node{}, fmt.Errorf("VLESS URI 缺少服务器地址")
	}
	port := 443
	if ps := u.Port(); ps != "" {
		p, perr := strconv.Atoi(ps)
		if perr != nil || p <= 0 || p > 65535 {
			return Node{}, fmt.Errorf("无效端口 %q", ps)
		}
		port = p
	}

	q := u.Query()
	sec := strings.ToLower(strings.TrimSpace(q.Get("security")))
	if sec == "" {
		if port == 443 {
			sec = "tls"
		} else {
			sec = "none"
		}
	}
	if sec != "none" && sec != "tls" {
		return Node{}, fmt.Errorf("内置 VLESS 仅支持标准 tcp/ws + none/tls（当前 security=%q，复杂传输请用外部插件）", sec)
	}
	if strings.TrimSpace(q.Get("pbk")) != "" || strings.TrimSpace(q.Get("flow")) != "" {
		return Node{}, fmt.Errorf("内置 VLESS 暂不支持 REALITY/XTLS-Vision（请通过 mihomo 等外部插件运行）")
	}
	netType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if netType == "" {
		netType = "tcp"
	}
	if netType != "tcp" && netType != "ws" {
		return Node{}, fmt.Errorf("内置 VLESS 暂仅支持 type=tcp|ws（当前 type=%q）", netType)
	}
	sni := strings.TrimSpace(q.Get("sni"))
	if sni == "" {
		sni = strings.TrimSpace(q.Get("peer"))
	}
	wsPath := strings.TrimSpace(q.Get("path"))
	wsHost := strings.TrimSpace(q.Get("host"))
	allowInsecure := strings.EqualFold(q.Get("allowInsecure"), "1") ||
		strings.EqualFold(q.Get("allowInsecure"), "true") ||
		strings.EqualFold(q.Get("insecure"), "1")

	name := strings.TrimSpace(u.Fragment)
	if name != "" {
		if unesc, uerr := url.QueryUnescape(name); uerr == nil {
			name = strings.TrimSpace(unesc)
		}
	}
	if name == "" {
		name = fmt.Sprintf("VLESS-%s:%d", host, port)
	}
	methodLabel := netType
	if sec == "tls" {
		methodLabel += "+tls"
	}
	return Node{
		Name:          name,
		Protocol:      "vless",
		Host:          host,
		Port:          port,
		Method:        methodLabel,
		UUID:          uuidStr,
		Security:      sec,
		SNI:           sni,
		AllowInsecure: allowInsecure,
		Network:       netType,
		WSPath:        wsPath,
		WSHost:        wsHost,
	}, nil
}

// ParseUUIDBytes parses a canonical 32-hex-digit (with or without hyphens) UUID into 16 bytes.
func ParseUUIDBytes(s string) ([16]byte, error) {
	var out [16]byte
	clean := strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	if len(clean) != 32 {
		return out, fmt.Errorf("无效 UUID %q", s)
	}
	for i := 0; i < 16; i++ {
		hi, ok1 := fromHexNibble(clean[i*2])
		lo, ok2 := fromHexNibble(clean[i*2+1])
		if !ok1 || !ok2 {
			return out, fmt.Errorf("无效 UUID %q", s)
		}
		out[i] = (hi << 4) | lo
	}
	return out, nil
}

func fromHexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func parseShadowsocksURI(raw string) (Node, error) {
	body := strings.TrimSpace(raw[5:]) // strip ss://
	var name string
	if idx := strings.IndexByte(body, '#'); idx >= 0 {
		if unesc, err := url.QueryUnescape(body[idx+1:]); err == nil {
			name = strings.TrimSpace(unesc)
		} else {
			name = strings.TrimSpace(body[idx+1:])
		}
		body = body[:idx]
	}
	// Strip optional SIP002 query string (?plugin=...)
	if idx := strings.IndexByte(body, '?'); idx >= 0 {
		body = body[:idx]
	}

	var method, password, hostPort string
	if at := strings.LastIndexByte(body, '@'); at >= 0 {
		// SIP002: ss://base64(method:pass)@host:port OR plaintext method:pass@host:port
		userPart := body[:at]
		hostPort = body[at+1:]
		if decoded, ok := decodeBase64Flexible(userPart); ok && strings.Contains(decoded, ":") {
			userPart = decoded
		}
		colon := strings.IndexByte(userPart, ':')
		if colon <= 0 {
			return Node{}, fmt.Errorf("无效的 SIP002 认证信息")
		}
		method = strings.TrimSpace(userPart[:colon])
		password = userPart[colon+1:]
	} else {
		// Legacy: ss://base64(method:pass@host:port)
		decoded, ok := decodeBase64Flexible(body)
		if !ok {
			return Node{}, fmt.Errorf("无效的 Shadowsocks Base64 编码")
		}
		at := strings.LastIndexByte(decoded, '@')
		if at <= 0 {
			return Node{}, fmt.Errorf("Shadowsocks URI 缺少服务器地址")
		}
		userPart := decoded[:at]
		hostPort = decoded[at+1:]
		colon := strings.IndexByte(userPart, ':')
		if colon <= 0 {
			return Node{}, fmt.Errorf("Shadowsocks URI 缺少加密方式")
		}
		method = strings.TrimSpace(userPart[:colon])
		password = userPart[colon+1:]
	}

	host, portStr, err := net.SplitHostPort(strings.TrimSpace(hostPort))
	if err != nil {
		return Node{}, fmt.Errorf("无效的主机端口 %q: %w", hostPort, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return Node{}, fmt.Errorf("无效端口 %q", portStr)
	}
	method = strings.ToLower(method)
	if !IsSupportedStandardCipher(method) {
		return Node{}, fmt.Errorf("不支持的加密方式 %q", method)
	}
	if name == "" {
		name = fmt.Sprintf("SS-%s:%d", host, port)
	}
	return Node{
		Name:     name,
		Protocol: "ss",
		Host:     host,
		Port:     port,
		Method:   method,
		Password: password,
	}, nil
}

func parseURLProxyURI(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, err
	}
	proto := NormalizeStandardProtocol(u.Scheme)
	if proto != "socks5" && proto != "http" && proto != "https" {
		return Node{}, fmt.Errorf("不支持的协议 %q", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return Node{}, fmt.Errorf("缺少代理主机")
	}
	portStr := u.Port()
	var port int
	if portStr == "" {
		switch proto {
		case "socks5":
			port = 1080
		case "https":
			port = 443
		default:
			port = 8080
		}
	} else {
		port, err = strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			return Node{}, fmt.Errorf("无效端口 %q", portStr)
		}
	}
	var user, pass string
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	name := strings.TrimSpace(u.Fragment)
	if name != "" {
		if unesc, uerr := url.QueryUnescape(name); uerr == nil {
			name = strings.TrimSpace(unesc)
		}
	}
	if name == "" {
		name = fmt.Sprintf("%s-%s:%d", strings.ToUpper(proto), host, port)
	}
	return Node{
		Name:     name,
		Protocol: proto,
		Host:     host,
		Port:     port,
		Username: user,
		Password: pass,
	}, nil
}

type jsonNodeItem struct {
	Name          string `json:"name"`
	Region        string `json:"region"`
	ISP           string `json:"isp"`
	Protocol      string `json:"protocol"`
	Type          string `json:"type"`
	Host          string `json:"host"`
	Server        string `json:"server"`
	Port          int    `json:"port"`
	Method        string `json:"method"`
	Cipher        string `json:"cipher"`
	Password      string `json:"password"`
	Username      string `json:"username"`
	UUID          string `json:"uuid"`
	Security      string `json:"security"`
	TLS           bool   `json:"tls"`
	SNI           string `json:"sni"`
	ServerName    string `json:"servername"`
	SkipCert      bool   `json:"skip-cert-verify"`
	AllowInsecure bool   `json:"allow_insecure"`
	Network       string          `json:"network"`
	WSPath        string          `json:"ws_path"`
	WSHost        string          `json:"ws_host"`
	Flow          string          `json:"flow"`
	RealityOpts   json.RawMessage `json:"reality-opts"`
	HasReality    bool            `json:"-"`
}

func parseStandardJSON(raw []byte) ([]Node, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("JSON 文件为空")
	}

	var items []jsonNodeItem
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("JSON 数组解析失败: %w", err)
		}
	} else if trimmed[0] == '{' {
		var envelope struct {
			Proxies []jsonNodeItem `json:"proxies"`
			Nodes   []jsonNodeItem `json:"nodes"`
			Servers []jsonNodeItem `json:"servers"`
			// Single inline node fields
			Name     string `json:"name"`
			Protocol string `json:"protocol"`
			Type     string `json:"type"`
			Host     string `json:"host"`
			Server   string `json:"server"`
			Port     int    `json:"port"`
			Method   string `json:"method"`
			Cipher   string `json:"cipher"`
			Password string `json:"password"`
			Username string `json:"username"`
			Region   string `json:"region"`
			ISP      string `json:"isp"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return nil, fmt.Errorf("JSON 对象解析失败: %w", err)
		}
		switch {
		case len(envelope.Proxies) > 0:
			items = envelope.Proxies
		case len(envelope.Nodes) > 0:
			items = envelope.Nodes
		case len(envelope.Servers) > 0:
			items = envelope.Servers
		case (envelope.Host != "" || envelope.Server != "") && envelope.Port > 0:
			items = []jsonNodeItem{{
				Name:     envelope.Name,
				Region:   envelope.Region,
				ISP:      envelope.ISP,
				Protocol: envelope.Protocol,
				Type:     envelope.Type,
				Host:     envelope.Host,
				Server:   envelope.Server,
				Port:     envelope.Port,
				Method:   envelope.Method,
				Cipher:   envelope.Cipher,
				Password: envelope.Password,
				Username: envelope.Username,
			}}
		}
	}

	return validateStandardItems(items)
}

func validateStandardItems(items []jsonNodeItem) ([]Node, error) {
	var out []Node
	seen := map[string]int{}
	for _, it := range items {
		host := strings.TrimSpace(it.Host)
		if host == "" {
			host = strings.TrimSpace(it.Server)
		}
		proto := strings.TrimSpace(it.Protocol)
		if proto == "" {
			proto = strings.TrimSpace(it.Type)
		}
		proto = NormalizeStandardProtocol(proto)
		if host == "" || it.Port <= 0 || it.Port > 65535 || !IsStandardProtocol(proto) {
			continue
		}
		method := strings.ToLower(strings.TrimSpace(it.Method))
		if method == "" {
			method = strings.ToLower(strings.TrimSpace(it.Cipher))
		}
		if proto == "ss" && !IsSupportedStandardCipher(method) {
			continue
		}
		sec := strings.ToLower(strings.TrimSpace(it.Security))
		if sec == "" && it.TLS {
			sec = "tls"
		}
		netType := strings.ToLower(strings.TrimSpace(it.Network))
		if proto == "vless" {
			if _, uerr := ParseUUIDBytes(it.UUID); uerr != nil {
				continue
			}
			// Delegate REALITY / XTLS-Vision nodes to external plugins (e.g. mihomo).
			if strings.TrimSpace(it.Flow) != "" || it.HasReality || len(bytes.TrimSpace(it.RealityOpts)) > 2 {
				continue
			}
			if sec == "" {
				sec = "none"
			}
			if sec != "none" && sec != "tls" {
				continue
			}
			if netType == "" {
				netType = "tcp"
			}
			if netType != "tcp" && netType != "ws" {
				continue
			}
			if method == "" {
				method = netType
				if sec == "tls" {
					method += "+tls"
				}
			}
		}
		sni := strings.TrimSpace(it.SNI)
		if sni == "" {
			sni = strings.TrimSpace(it.ServerName)
		}
		name := strings.TrimSpace(it.Name)
		if name == "" {
			name = fmt.Sprintf("%s-%s:%d", strings.ToUpper(proto), host, it.Port)
		}
		name = ensureUniqueNodeName(name, net.JoinHostPort(host, strconv.Itoa(it.Port)), seen)
		out = append(out, Node{
			Name:          name,
			Region:        strings.TrimSpace(it.Region),
			ISP:           strings.TrimSpace(it.ISP),
			Protocol:      proto,
			Host:          host,
			Port:          it.Port,
			Method:        method,
			Password:      it.Password,
			Username:      it.Username,
			UUID:          strings.TrimSpace(it.UUID),
			Security:      sec,
			SNI:           sni,
			AllowInsecure: it.AllowInsecure || it.SkipCert,
			Network:       netType,
			WSPath:        strings.TrimSpace(it.WSPath),
			WSHost:        strings.TrimSpace(it.WSHost),
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("未找到标准协议节点（支持 vless / ss / socks5 / http / https）")
	}
	return out, nil
}

// parseClashYAML extracts standard ss / socks5 / http entries from Clash/Mihomo YAML files
// without adding an external YAML dependency.
func parseClashYAML(raw []byte) ([]Node, error) {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	inProxies := false
	var items []jsonNodeItem
	var cur *jsonNodeItem

	flush := func() {
		if cur != nil {
			items = append(items, *cur)
			cur = nil
		}
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " \t"))
		if indent == 0 {
			flush()
			inProxies = strings.HasPrefix(trimmed, "proxies:")
			continue
		}
		if !inProxies {
			continue
		}

		// Inline flow map: - {name: HK, type: ss, server: 1.2.3.4, port: 8388, cipher: aes-256-gcm, password: secret}
		if strings.HasPrefix(trimmed, "-") && strings.Contains(trimmed, "{") && strings.Contains(trimmed, "}") {
			flush()
			start := strings.IndexByte(trimmed, '{')
			end := strings.LastIndexByte(trimmed, '}')
			if start >= 0 && end > start {
				it := parseYAMLFlowMap(trimmed[start+1 : end])
				items = append(items, it)
			}
			continue
		}

		// Block list item start: - name: ...
		if strings.HasPrefix(trimmed, "- ") {
			flush()
			cur = &jsonNodeItem{}
			applyYAMLKV(cur, strings.TrimSpace(trimmed[2:]))
			continue
		}
		if cur != nil {
			applyYAMLKV(cur, trimmed)
		}
	}
	flush()
	return validateStandardItems(items)
}

func parseYAMLFlowMap(body string) jsonNodeItem {
	var it jsonNodeItem
	for _, part := range splitYAMLFlowPairs(body) {
		applyYAMLKV(&it, strings.TrimSpace(part))
	}
	return it
}

func splitYAMLFlowPairs(s string) []string {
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

func applyYAMLKV(it *jsonNodeItem, kv string) {
	idx := strings.IndexByte(kv, ':')
	if idx <= 0 {
		return
	}
	key := strings.ToLower(strings.TrimSpace(kv[:idx]))
	val := strings.TrimSpace(kv[idx+1:])
	val = strings.Trim(val, `"'`)
	switch key {
	case "name":
		it.Name = val
	case "type", "protocol":
		it.Type = val
	case "server", "host":
		it.Server = val
	case "port":
		if p, err := strconv.Atoi(val); err == nil {
			it.Port = p
		}
	case "cipher", "method":
		it.Cipher = val
	case "password":
		it.Password = val
	case "username":
		it.Username = val
	case "uuid":
		it.UUID = val
	case "tls":
		it.TLS = strings.EqualFold(val, "true") || val == "1"
	case "security":
		it.Security = val
	case "sni", "servername":
		it.SNI = val
	case "skip-cert-verify", "allow_insecure":
		it.AllowInsecure = strings.EqualFold(val, "true") || val == "1"
	case "network":
		it.Network = val
	case "path":
		it.WSPath = val
	case "flow":
		it.Flow = val
	case "reality-opts", "public-key":
		it.HasReality = true
	}
}

func ensureUniqueNodeName(name, fallback string, seen map[string]int) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = fallback
	}
	seen[name]++
	if seen[name] > 1 {
		return fmt.Sprintf("%s #%d", name, seen[name])
	}
	return name
}

func tryDecodeBase64Subscription(s string) (string, bool) {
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
	if s == "" {
		return "", false
	}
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
