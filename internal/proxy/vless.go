package proxy

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// handshakeUpstreamVLESS establishes a standard VLESS v0 TCP tunnel over raw TCP, TLS, or WebSocket.
func handshakeUpstreamVLESS(ctx context.Context, rawConn net.Conn, node Node, targetAddr string, timeout time.Duration) (net.Conn, error) {
	uuidBytes, err := ParseUUIDBytes(node.UUID)
	if err != nil {
		return nil, err
	}

	c := rawConn
	if strings.EqualFold(node.Security, "tls") {
		sni := strings.TrimSpace(node.SNI)
		if sni == "" {
			sni = node.Host
		}
		tc := tls.Client(c, &tls.Config{
			ServerName:         sni,
			InsecureSkipVerify: node.AllowInsecure,
			MinVersion:         tls.VersionTLS12,
		})
		_ = tc.SetDeadline(time.Now().Add(timeout))
		if herr := tc.HandshakeContext(ctx); herr != nil {
			return nil, fmt.Errorf("VLESS TLS 握手失败: %w", herr)
		}
		_ = tc.SetDeadline(time.Time{})
		c = tc
	}

	if strings.EqualFold(node.Network, "ws") {
		wsPath := strings.TrimSpace(node.WSPath)
		if wsPath == "" {
			wsPath = "/"
		}
		if !strings.HasPrefix(wsPath, "/") {
			wsPath = "/" + wsPath
		}
		wsHost := strings.TrimSpace(node.WSHost)
		if wsHost == "" {
			wsHost = strings.TrimSpace(node.SNI)
		}
		if wsHost == "" {
			wsHost = node.Host
		}
		wc, werr := upgradeClientWebSocket(c, wsHost, wsPath, timeout)
		if werr != nil {
			return nil, fmt.Errorf("VLESS WebSocket 握手失败: %w", werr)
		}
		c = wc
	}

	reqHeader, err := encodeVLESSHeader(uuidBytes, targetAddr)
	if err != nil {
		return nil, err
	}
	_ = c.SetWriteDeadline(time.Now().Add(timeout))
	if _, err := c.Write(reqHeader); err != nil {
		return nil, fmt.Errorf("发送 VLESS 请求头失败: %w", err)
	}
	_ = c.SetWriteDeadline(time.Time{})

	return &vlessConn{Conn: c}, nil
}

// encodeVLESSHeader builds standard VLESS v0 TCP request header:
// [ver=0] [16-byte UUID] [addonsLen=0] [cmd=1(TCP)] [2-byte BE port] [atyp(1=IPv4,2=Domain,3=IPv6)] [addr]
func encodeVLESSHeader(uuid [16]byte, targetAddr string) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("无效目标端口 %q", portStr)
	}

	hdr := make([]byte, 0, 24+len(host))
	hdr = append(hdr, 0x00)
	hdr = append(hdr, uuid[:]...)
	hdr = append(hdr, 0x00) // addons length = 0
	hdr = append(hdr, 0x01) // command = TCP
	hdr = binary.BigEndian.AppendUint16(hdr, uint16(port))

	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			hdr = append(hdr, 0x01)
			hdr = append(hdr, ip4...)
		} else {
			hdr = append(hdr, 0x03)
			hdr = append(hdr, ip.To16()...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return nil, fmt.Errorf("无效目标域名 %q", host)
		}
		hdr = append(hdr, 0x02, byte(len(host)))
		hdr = append(hdr, host...)
	}
	return hdr, nil
}

// vlessConn strips the standard VLESS v0 2-byte (+addons) response prefix on first Read.
type vlessConn struct {
	net.Conn
	rMu         sync.Mutex
	respChecked bool
}

func (c *vlessConn) Read(p []byte) (int, error) {
	c.rMu.Lock()
	if !c.respChecked {
		var hdr [2]byte
		if _, err := io.ReadFull(c.Conn, hdr[:]); err != nil {
			c.rMu.Unlock()
			return 0, err
		}
		if hdr[0] != 0x00 {
			c.rMu.Unlock()
			return 0, fmt.Errorf("不支持的 VLESS 响应版本: %d", hdr[0])
		}
		if hdr[1] > 0 {
			if _, err := io.CopyN(io.Discard, c.Conn, int64(hdr[1])); err != nil {
				c.rMu.Unlock()
				return 0, err
			}
		}
		c.respChecked = true
	}
	c.rMu.Unlock()
	return c.Conn.Read(p)
}

// --- Zero-dependency RFC 6455 Client WebSocket Stream for VLESS over WS ---

const wsAcceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func upgradeClientWebSocket(conn net.Conn, host, path string, timeout time.Duration) (net.Conn, error) {
	var keyRaw [16]byte
	if _, err := io.ReadFull(rand.Reader, keyRaw[:]); err != nil {
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyRaw[:])

	_ = conn.SetDeadline(time.Now().Add(timeout))
	defer conn.SetDeadline(time.Time{})

	reqStr := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, host, secKey,
	)
	if _, err := io.WriteString(conn, reqStr); err != nil {
		return nil, err
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("WebSocket 升级失败: %s", resp.Status)
	}
	sum := sha1.Sum([]byte(secKey + wsAcceptGUID))
	wantAccept := base64.StdEncoding.EncodeToString(sum[:])
	if got := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")); got != "" && got != wantAccept {
		return nil, fmt.Errorf("WebSocket Sec-WebSocket-Accept 校验不匹配")
	}

	return &wsStreamConn{Conn: conn, br: br}, nil
}

type wsStreamConn struct {
	net.Conn
	br   *bufio.Reader
	rMu  sync.Mutex
	rBuf []byte
	wMu  sync.Mutex
}

func (c *wsStreamConn) Write(p []byte) (int, error) {
	c.wMu.Lock()
	defer c.wMu.Unlock()

	var mask [4]byte
	if _, err := io.ReadFull(rand.Reader, mask[:]); err != nil {
		return 0, err
	}
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x82) // FIN + Binary opcode
	n := len(p)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 65535:
		hdr = append(hdr, 0x80|126)
		hdr = binary.BigEndian.AppendUint16(hdr, uint16(n))
	default:
		hdr = append(hdr, 0x80|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	hdr = append(hdr, mask[:]...)

	frame := make([]byte, len(hdr)+n)
	copy(frame, hdr)
	for i := 0; i < n; i++ {
		frame[len(hdr)+i] = p[i] ^ mask[i&3]
	}
	if _, err := c.Conn.Write(frame); err != nil {
		return 0, err
	}
	return n, nil
}

func (c *wsStreamConn) Read(p []byte) (int, error) {
	c.rMu.Lock()
	defer c.rMu.Unlock()

	if len(c.rBuf) > 0 {
		n := copy(p, c.rBuf)
		c.rBuf = c.rBuf[n:]
		return n, nil
	}

	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
			return 0, err
		}
		opcode := hdr[0] & 0x0F
		masked := hdr[1]&0x80 != 0
		length := uint64(hdr[1] & 0x7F)
		switch length {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, err
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.br, b[:]); err != nil {
				return 0, err
			}
			length = binary.BigEndian.Uint64(b[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return 0, err
			}
		}
		if length > 16*1024*1024 {
			return 0, fmt.Errorf("WebSocket 帧过大: %d", length)
		}
		payload := make([]byte, int(length))
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i&3]
			}
		}

		switch opcode {
		case 0x08: // Close
			return 0, io.EOF
		case 0x09: // Ping -> ignore or continue
			continue
		case 0x0A: // Pong
			continue
		case 0x00, 0x01, 0x02: // Continuation / Text / Binary
			if len(payload) == 0 {
				continue
			}
			n := copy(p, payload)
			if n < len(payload) {
				c.rBuf = append(c.rBuf[:0], payload[n:]...)
			}
			return n, nil
		}
	}
}
