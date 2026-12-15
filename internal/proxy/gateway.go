package proxy

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// StandardGateway is MCore's built-in pure-Go local SOCKS5 + HTTP CONNECT proxy server
// forwarding exclusively over standard open protocols (Shadowsocks RFC, SOCKS5 RFC 1928, HTTP/HTTPS CONNECT).
type StandardGateway struct {
	SOCKSListen string
	HTTPListen  string
	Node        Node
	DialTimeout time.Duration
	IdleTimeout time.Duration
	Logger      *slog.Logger
	Ready       func()
}

// Run starts local SOCKS5 and HTTP listeners until ctx is cancelled.
func (g *StandardGateway) Run(ctx context.Context) error {
	if g.SOCKSListen == "" && g.HTTPListen == "" {
		return fmt.Errorf("未配置本地监听地址")
	}
	if g.DialTimeout <= 0 {
		g.DialTimeout = 10 * time.Second
	}
	if g.IdleTimeout <= 0 {
		g.IdleTimeout = 120 * time.Second
	}

	var (
		socksLn net.Listener
		httpLn  net.Listener
		err     error
	)
	if g.SOCKSListen != "" {
		socksLn, err = net.Listen("tcp", g.SOCKSListen)
		if err != nil {
			return fmt.Errorf("SOCKS5 监听 %s 失败: %w", g.SOCKSListen, err)
		}
		defer socksLn.Close()
	}
	if g.HTTPListen != "" {
		httpLn, err = net.Listen("tcp", g.HTTPListen)
		if err != nil {
			return fmt.Errorf("HTTP 监听 %s 失败: %w", g.HTTPListen, err)
		}
		defer httpLn.Close()
	}

	if g.Ready != nil {
		g.Ready()
	}

	var connMu sync.Mutex
	var closed bool
	activeConns := map[net.Conn]struct{}{}
	trackConn := func(c net.Conn) bool {
		connMu.Lock()
		if closed {
			connMu.Unlock()
			_ = c.Close()
			return false
		}
		activeConns[c] = struct{}{}
		connMu.Unlock()
		return true
	}
	untrackConn := func(c net.Conn) {
		connMu.Lock()
		delete(activeConns, c)
		connMu.Unlock()
	}

	go func() {
		<-ctx.Done()
		if socksLn != nil {
			_ = socksLn.Close()
		}
		if httpLn != nil {
			_ = httpLn.Close()
		}
		connMu.Lock()
		closed = true
		for c := range activeConns {
			_ = c.Close()
		}
		connMu.Unlock()
	}()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	if socksLn != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				conn, aerr := socksLn.Accept()
				if aerr != nil {
					if ctx.Err() == nil {
						errCh <- aerr
					}
					return
				}
				if !trackConn(conn) {
					return
				}
				wg.Add(1)
				go func(c net.Conn) {
					defer wg.Done()
					defer untrackConn(c)
					g.handleSOCKS5(ctx, c, trackConn, untrackConn)
				}(conn)
			}
		}()
	}

	if httpLn != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				conn, aerr := httpLn.Accept()
				if aerr != nil {
					if ctx.Err() == nil {
						errCh <- aerr
					}
					return
				}
				if !trackConn(conn) {
					return
				}
				wg.Add(1)
				go func(c net.Conn) {
					defer wg.Done()
					defer untrackConn(c)
					g.handleHTTP(ctx, c, trackConn, untrackConn)
				}(conn)
			}
		}()
	}

	wg.Wait()
	select {
	case e := <-errCh:
		return e
	default:
		return nil
	}
}

func (g *StandardGateway) handleSOCKS5(ctx context.Context, client net.Conn, trackConn func(net.Conn) bool, untrackConn func(net.Conn)) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))

	var hdr [2]byte
	if _, err := io.ReadFull(client, hdr[:]); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	// Reply: SOCKS5, no authentication required.
	if _, err := client.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	var req [4]byte
	if _, err := io.ReadFull(client, req[:]); err != nil || req[0] != 0x05 || req[1] != 0x01 {
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	target, err := readSOCKS5Address(client, req[3])
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	up, err := DialStandard(ctx, g.Node, target, g.DialTimeout)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	if !trackConn(up) {
		return
	}
	defer untrackConn(up)
	defer up.Close()

	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})
	relayBidirectional(client, up, g.IdleTimeout)
}

func (g *StandardGateway) handleHTTP(ctx context.Context, client net.Conn, trackConn func(net.Conn) bool, untrackConn func(net.Conn)) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))

	br := bufio.NewReader(client)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}

	if req.Method == http.MethodConnect {
		target := req.Host
		if !strings.Contains(target, ":") {
			target = net.JoinHostPort(target, "443")
		}
		up, derr := DialStandard(ctx, g.Node, target, g.DialTimeout)
		if derr != nil {
			_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
			return
		}
		if !trackConn(up) {
			return
		}
		defer untrackConn(up)
		defer up.Close()
		if _, werr := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); werr != nil {
			return
		}
		_ = client.SetDeadline(time.Time{})
		relayBidirectional(bufferedConn{Conn: client, r: br}, up, g.IdleTimeout)
		return
	}

	// Plain HTTP proxy request: dial target host and forward HTTP/1.1 request cleanly.
	host := req.URL.Host
	if host == "" {
		host = req.Host
	}
	if host == "" {
		_, _ = io.WriteString(client, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
		return
	}
	target := host
	if _, _, splitErr := net.SplitHostPort(target); splitErr != nil {
		target = net.JoinHostPort(target, "80")
	}
	up, derr := DialStandard(ctx, g.Node, target, g.DialTimeout)
	if derr != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	if !trackConn(up) {
		return
	}
	defer untrackConn(up)
	defer up.Close()

	req.RequestURI = ""
	req.URL.Scheme = ""
	req.URL.Host = ""
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	req.Header.Set("Connection", "close")
	if err := req.Write(up); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})
	relayBidirectional(bufferedConn{Conn: client, r: br}, up, g.IdleTimeout)
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b bufferedConn) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func relayBidirectional(a, b net.Conn, idle time.Duration) {
	var wg sync.WaitGroup
	wg.Add(2)
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			if idle > 0 {
				_ = src.SetReadDeadline(time.Now().Add(idle))
			}
			n, rerr := src.Read(buf)
			if n > 0 {
				if idle > 0 {
					_ = dst.SetWriteDeadline(time.Now().Add(idle))
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}
	go pipe(a, b)
	go pipe(b, a)
	wg.Wait()
}

// DialStandard establishes a tunnel to targetAddr (host:port) through a standard open-protocol Node.
func DialStandard(ctx context.Context, node Node, targetAddr string, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	d := &net.Dialer{Timeout: timeout}
	rawConn, err := d.DialContext(ctx, "tcp", node.Addr())
	if err != nil {
		return nil, err
	}

	proto := NormalizeStandardProtocol(node.Protocol)
	switch proto {
	case "socks5":
		conn, herr := handshakeUpstreamSOCKS5(rawConn, node.Username, node.Password, targetAddr, timeout)
		if herr != nil {
			_ = rawConn.Close()
			return nil, herr
		}
		return conn, nil
	case "http", "https":
		c := rawConn
		if proto == "https" {
			tc := tls.Client(rawConn, &tls.Config{ServerName: node.Host, MinVersion: tls.VersionTLS12})
			_ = tc.SetDeadline(time.Now().Add(timeout))
			if herr := tc.HandshakeContext(ctx); herr != nil {
				_ = rawConn.Close()
				return nil, herr
			}
			c = tc
		}
		conn, herr := handshakeUpstreamHTTPConnect(c, node.Username, node.Password, targetAddr, timeout)
		if herr != nil {
			_ = c.Close()
			return nil, herr
		}
		return conn, nil
	case "ss":
		conn, herr := handshakeUpstreamShadowsocks(rawConn, node.Method, node.Password, targetAddr, timeout)
		if herr != nil {
			_ = rawConn.Close()
			return nil, herr
		}
		return conn, nil
	case "vless":
		conn, herr := handshakeUpstreamVLESS(ctx, rawConn, node, targetAddr, timeout)
		if herr != nil {
			_ = rawConn.Close()
			return nil, herr
		}
		return conn, nil
	default:
		_ = rawConn.Close()
		return nil, fmt.Errorf("内置引擎不支持协议 %q（可通过外部插件扩展）", node.Protocol)
	}
}

func handshakeUpstreamSOCKS5(conn net.Conn, user, pass, targetAddr string, timeout time.Duration) (net.Conn, error) {
	_ = conn.SetDeadline(time.Now().Add(timeout))
	defer conn.SetDeadline(time.Time{})

	methods := []byte{0x00}
	if user != "" || pass != "" {
		methods = []byte{0x00, 0x02}
	}
	greet := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greet); err != nil {
		return nil, err
	}
	var resp [2]byte
	if _, err := io.ReadFull(conn, resp[:]); err != nil {
		return nil, err
	}
	if resp[0] != 0x05 {
		return nil, fmt.Errorf("上游 SOCKS5 响应版本异常: %d", resp[0])
	}
	if resp[1] == 0x02 {
		if len(user) > 255 || len(pass) > 255 {
			return nil, fmt.Errorf("SOCKS5 认证凭据过长")
		}
		auth := make([]byte, 0, 3+len(user)+len(pass))
		auth = append(auth, 0x01, byte(len(user)))
		auth = append(auth, user...)
		auth = append(auth, byte(len(pass)))
		auth = append(auth, pass...)
		if _, err := conn.Write(auth); err != nil {
			return nil, err
		}
		var aresp [2]byte
		if _, err := io.ReadFull(conn, aresp[:]); err != nil {
			return nil, err
		}
		if aresp[1] != 0x00 {
			return nil, fmt.Errorf("上游 SOCKS5 用户名/密码认证失败")
		}
	} else if resp[1] != 0x00 {
		return nil, fmt.Errorf("上游 SOCKS5 不支持当前认证方式 (%d)", resp[1])
	}

	addrBytes, err := encodeSOCKS5Address(targetAddr)
	if err != nil {
		return nil, err
	}
	req := append([]byte{0x05, 0x01, 0x00}, addrBytes...)
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	var cresp [4]byte
	if _, err := io.ReadFull(conn, cresp[:]); err != nil {
		return nil, err
	}
	if cresp[0] != 0x05 || cresp[1] != 0x00 {
		return nil, fmt.Errorf("上游 SOCKS5 连接目标失败 (code=%d)", cresp[1])
	}
	if _, err := readSOCKS5Address(conn, cresp[3]); err != nil {
		return nil, err
	}
	return conn, nil
}

func handshakeUpstreamHTTPConnect(conn net.Conn, user, pass, targetAddr string, timeout time.Duration) (net.Conn, error) {
	_ = conn.SetDeadline(time.Now().Add(timeout))
	defer conn.SetDeadline(time.Time{})

	var b strings.Builder
	fmt.Fprintf(&b, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", targetAddr, targetAddr)
	if user != "" || pass != "" {
		cred := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		fmt.Fprintf(&b, "Proxy-Authorization: Basic %s\r\n", cred)
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(conn, b.String()); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("上游 HTTP 代理 CONNECT 失败: %s", resp.Status)
	}
	if br.Buffered() > 0 {
		return bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

// --- Standard Shadowsocks RFC Client (ATYP 0x01 / 0x03 / 0x04 only) ---

func handshakeUpstreamShadowsocks(conn net.Conn, method, password, targetAddr string, timeout time.Duration) (net.Conn, error) {
	addrHeader, err := encodeSOCKS5Address(targetAddr)
	if err != nil {
		return nil, err
	}
	m := strings.ToLower(strings.TrimSpace(method))
	var ssConn net.Conn
	switch m {
	case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305":
		ssConn, err = newSSAEADConn(conn, m, password)
	case "aes-128-cfb", "aes-192-cfb", "aes-256-cfb":
		ssConn, err = newSSCFBConn(conn, m, password)
	default:
		return nil, fmt.Errorf("不支持的 Shadowsocks 加密方式: %s", method)
	}
	if err != nil {
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(timeout))
	_, err = ssConn.Write(addrHeader)
	_ = conn.SetWriteDeadline(time.Time{})
	if err != nil {
		return nil, err
	}
	return ssConn, nil
}

func evpBytesToKey(password string, keyLen int) []byte {
	var b, prev []byte
	h := md5.New()
	for len(b) < keyLen {
		h.Reset()
		h.Write(prev)
		h.Write([]byte(password))
		prev = h.Sum(nil)
		b = append(b, prev...)
	}
	return b[:keyLen]
}

// Standard Shadowsocks AEAD (SIP004 / SIP007)
const ssAEADMaxPayload = 0x3FFF

type ssAEADSpec struct {
	keyLen  int
	saltLen int
	newAEAD func(key []byte) (cipher.AEAD, error)
}

func lookupSSAEAD(method string) (ssAEADSpec, error) {
	aesGCM := func(key []byte) (cipher.AEAD, error) {
		blk, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(blk)
	}
	switch method {
	case "aes-128-gcm":
		return ssAEADSpec{keyLen: 16, saltLen: 16, newAEAD: aesGCM}, nil
	case "aes-192-gcm":
		return ssAEADSpec{keyLen: 24, saltLen: 24, newAEAD: aesGCM}, nil
	case "aes-256-gcm":
		return ssAEADSpec{keyLen: 32, saltLen: 32, newAEAD: aesGCM}, nil
	case "chacha20-ietf-poly1305":
		return ssAEADSpec{keyLen: 32, saltLen: 32, newAEAD: chacha20poly1305.New}, nil
	case "xchacha20-ietf-poly1305":
		return ssAEADSpec{keyLen: 32, saltLen: 32, newAEAD: chacha20poly1305.NewX}, nil
	default:
		return ssAEADSpec{}, fmt.Errorf("未知 AEAD 算法 %s", method)
	}
}

type ssAEADConn struct {
	net.Conn
	spec   ssAEADSpec
	psk    []byte
	wMu    sync.Mutex
	wAEAD  cipher.AEAD
	wNonce []byte
	rMu    sync.Mutex
	rAEAD  cipher.AEAD
	rNonce []byte
	rBuf   []byte
}

func newSSAEADConn(conn net.Conn, method, password string) (net.Conn, error) {
	spec, err := lookupSSAEAD(method)
	if err != nil {
		return nil, err
	}
	return &ssAEADConn{
		Conn: conn,
		spec: spec,
		psk:  evpBytesToKey(password, spec.keyLen),
	}, nil
}

func deriveSSSubkey(psk, salt []byte, keyLen int) ([]byte, error) {
	r := hkdf.New(sha1.New, psk, salt, []byte("ss-subkey"))
	sub := make([]byte, keyLen)
	if _, err := io.ReadFull(r, sub); err != nil {
		return nil, err
	}
	return sub, nil
}

func incrementLE(nonce []byte) {
	for i := range nonce {
		nonce[i]++
		if nonce[i] != 0 {
			return
		}
	}
}

func (c *ssAEADConn) Write(p []byte) (int, error) {
	c.wMu.Lock()
	defer c.wMu.Unlock()

	if c.wAEAD == nil {
		salt := make([]byte, c.spec.saltLen)
		if _, err := io.ReadFull(rand.Reader, salt); err != nil {
			return 0, err
		}
		sub, err := deriveSSSubkey(c.psk, salt, c.spec.keyLen)
		if err != nil {
			return 0, err
		}
		aead, err := c.spec.newAEAD(sub)
		if err != nil {
			return 0, err
		}
		if _, err := c.Conn.Write(salt); err != nil {
			return 0, err
		}
		c.wAEAD = aead
		c.wNonce = make([]byte, aead.NonceSize())
	}

	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > ssAEADMaxPayload {
			chunk = p[:ssAEADMaxPayload]
		}
		var lenBuf [2]byte
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(chunk)))
		encLen := c.wAEAD.Seal(nil, c.wNonce, lenBuf[:], nil)
		incrementLE(c.wNonce)
		encBody := c.wAEAD.Seal(nil, c.wNonce, chunk, nil)
		incrementLE(c.wNonce)

		frame := make([]byte, 0, len(encLen)+len(encBody))
		frame = append(frame, encLen...)
		frame = append(frame, encBody...)
		if _, err := c.Conn.Write(frame); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (c *ssAEADConn) Read(p []byte) (int, error) {
	c.rMu.Lock()
	defer c.rMu.Unlock()

	if len(c.rBuf) > 0 {
		n := copy(p, c.rBuf)
		c.rBuf = c.rBuf[n:]
		return n, nil
	}

	if c.rAEAD == nil {
		salt := make([]byte, c.spec.saltLen)
		if _, err := io.ReadFull(c.Conn, salt); err != nil {
			return 0, err
		}
		sub, err := deriveSSSubkey(c.psk, salt, c.spec.keyLen)
		if err != nil {
			return 0, err
		}
		aead, err := c.spec.newAEAD(sub)
		if err != nil {
			return 0, err
		}
		c.rAEAD = aead
		c.rNonce = make([]byte, aead.NonceSize())
	}

	overhead := c.rAEAD.Overhead()
	encLen := make([]byte, 2+overhead)
	if _, err := io.ReadFull(c.Conn, encLen); err != nil {
		return 0, err
	}
	decLen, err := c.rAEAD.Open(nil, c.rNonce, encLen, nil)
	if err != nil {
		return 0, fmt.Errorf("Shadowsocks AEAD 长度解密失败: %w", err)
	}
	incrementLE(c.rNonce)
	payloadLen := int(binary.BigEndian.Uint16(decLen)) & ssAEADMaxPayload
	if payloadLen == 0 {
		return 0, errors.New("Shadowsocks AEAD 空分片")
	}

	encBody := make([]byte, payloadLen+overhead)
	if _, err := io.ReadFull(c.Conn, encBody); err != nil {
		return 0, err
	}
	plain, err := c.rAEAD.Open(nil, c.rNonce, encBody, nil)
	if err != nil {
		return 0, fmt.Errorf("Shadowsocks AEAD 载荷解密失败: %w", err)
	}
	incrementLE(c.rNonce)

	n := copy(p, plain)
	if n < len(plain) {
		c.rBuf = append(c.rBuf[:0], plain[n:]...)
	}
	return n, nil
}

// Standard Shadowsocks AES-CFB Stream Cipher (legacy standard)
type ssCFBConn struct {
	net.Conn
	key []byte
	wMu sync.Mutex
	enc cipher.Stream
	rMu sync.Mutex
	dec cipher.Stream
}

func newSSCFBConn(conn net.Conn, method, password string) (net.Conn, error) {
	var keyLen int
	switch method {
	case "aes-128-cfb":
		keyLen = 16
	case "aes-192-cfb":
		keyLen = 24
	case "aes-256-cfb":
		keyLen = 32
	default:
		return nil, fmt.Errorf("未知 CFB 算法 %s", method)
	}
	return &ssCFBConn{
		Conn: conn,
		key:  evpBytesToKey(password, keyLen),
	}, nil
}

func (c *ssCFBConn) Write(p []byte) (int, error) {
	c.wMu.Lock()
	defer c.wMu.Unlock()

	if c.enc == nil {
		blk, err := aes.NewCipher(c.key)
		if err != nil {
			return 0, err
		}
		iv := make([]byte, aes.BlockSize)
		if _, err := io.ReadFull(rand.Reader, iv); err != nil {
			return 0, err
		}
		if _, err := c.Conn.Write(iv); err != nil {
			return 0, err
		}
		c.enc = cipher.NewCFBEncrypter(blk, iv)
	}
	out := make([]byte, len(p))
	c.enc.XORKeyStream(out, p)
	return c.Conn.Write(out)
}

func (c *ssCFBConn) Read(p []byte) (int, error) {
	c.rMu.Lock()
	defer c.rMu.Unlock()

	if c.dec == nil {
		blk, err := aes.NewCipher(c.key)
		if err != nil {
			return 0, err
		}
		iv := make([]byte, aes.BlockSize)
		if _, err := io.ReadFull(c.Conn, iv); err != nil {
			return 0, err
		}
		c.dec = cipher.NewCFBDecrypter(blk, iv)
	}
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.dec.XORKeyStream(p[:n], p[:n])
	}
	return n, err
}

// --- Standard SOCKS5 RFC 1928 Address Encoding (ATYP 0x01 / 0x03 / 0x04) ---

func encodeSOCKS5Address(targetAddr string) ([]byte, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("无效目标端口: %s", portStr)
	}
	var out []byte
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			out = append(out, 0x01)
			out = append(out, ip4...)
		} else {
			out = append(out, 0x04)
			out = append(out, ip.To16()...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return nil, fmt.Errorf("无效目标域名: %s", host)
		}
		out = append(out, 0x03, byte(len(host)))
		out = append(out, host...)
	}
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], uint16(port))
	out = append(out, pb[:]...)
	return out, nil
}

func readSOCKS5Address(r io.Reader, atyp byte) (string, error) {
	var host string
	switch atyp {
	case 0x01:
		var ip [4]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return "", err
		}
		dom := make([]byte, int(l[0]))
		if _, err := io.ReadFull(r, dom); err != nil {
			return "", err
		}
		host = string(dom)
	case 0x04:
		var ip [16]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	default:
		return "", fmt.Errorf("不支持的 SOCKS5 地址类型: 0x%02x", atyp)
	}
	var pb [2]byte
	if _, err := io.ReadFull(r, pb[:]); err != nil {
		return "", err
	}
	port := int(binary.BigEndian.Uint16(pb[:]))
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}
