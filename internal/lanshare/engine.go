package lanshare

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultDiscoveryPort = 42777
	DefaultTransferPort  = 42778
	ChannelAll           = "all"
	maxOfferFileCount    = 64
	maxTransferBytes     = 2 * 1024 * 1024 * 1024 // 2 GB per file
)

// Peer describes another device discovered on the LAN or connected manually.
type Peer struct {
	PeerID   string    `json:"peer_id"`
	Name     string    `json:"name"`
	OS       string    `json:"os"`
	Address  string    `json:"address"` // ip:port
	Version  string    `json:"version"`
	Manual   bool      `json:"manual,omitempty"`
	LastSeen time.Time `json:"last_seen"`
}

// FileMeta describes a single file proposed in a LAN transfer offer.
type FileMeta struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// PendingOffer represents an incoming file transfer awaiting recipient approval.
type PendingOffer struct {
	OfferID   string     `json:"offer_id"`
	FromPeer  string     `json:"from_peer"`
	FromName  string     `json:"from_name"`
	FromAddr  string     `json:"from_addr"`
	Files     []FileMeta `json:"files"`
	Status    string     `json:"status"` // pending | accepted | rejected | completed
	Token     string     `json:"-"`
	CreatedAt time.Time  `json:"created_at"`
}

// WebShareLink is a temporary LAN browser download link for peers without the app.
type WebShareLink struct {
	Token     string    `json:"token"`
	URL       string    `json:"url"`
	FileName  string    `json:"file_name"`
	FilePath  string    `json:"file_path"`
	Size      int64     `json:"size"`
	PIN       string    `json:"pin,omitempty"`
	Downloads int       `json:"downloads"`
	CreatedAt time.Time `json:"created_at"`
}

// TransferRecord records a completed or failed sent/received LAN transfer.
type TransferRecord struct {
	ID        string    `json:"id"`
	Direction string    `json:"direction"` // send | receive
	PeerID    string    `json:"peer_id,omitempty"`
	PeerName  string    `json:"peer_name"`
	FileName  string    `json:"file_name"`
	LocalPath string    `json:"local_path"`
	Size      int64     `json:"size"`
	Status    string    `json:"status"` // done | rejected | error
	Error     string    `json:"error,omitempty"`
	At        time.Time `json:"at"`
}

// ChatMessage represents a LAN group broadcast or 1v1 direct chat message.
type ChatMessage struct {
	ID       string    `json:"id"`
	Channel  string    `json:"channel"` // "all" or remote peer_id
	FromPeer string    `json:"from_peer"`
	FromName string    `json:"from_name"`
	FromAddr string    `json:"from_addr,omitempty"`
	Text     string    `json:"text"`
	Self     bool      `json:"self,omitempty"`
	Kind     string    `json:"kind,omitempty"` // text | file
	At       time.Time `json:"at"`
}

// Config configures a local LAN file sharing & chat Engine.
type Config struct {
	DeviceName    string
	Version       string
	ReceiveDir    string
	ListenAddr    string // default ":42778" (auto-fallback to ":0" if occupied)
	DiscoveryPort int    // default 42777; set < 0 to disable UDP discovery (tests)
	OnStateChange func()
	OnOffer       func(PendingOffer)
	OnChat        func(ChatMessage)
}

type beaconPacket struct {
	Magic    string `json:"magic"`
	PeerID   string `json:"peer_id"`
	Name     string `json:"name"`
	OS       string `json:"os"`
	HTTPPort int    `json:"http_port"`
	Version  string `json:"version"`
}

type udpChatPacket struct {
	Magic    string `json:"magic"`
	MsgID    string `json:"msg_id"`
	FromPeer string `json:"from_peer"`
	FromName string `json:"from_name"`
	HTTPPort int    `json:"http_port"`
	Text     string `json:"text"`
}

// Engine runs pure-Go zero-config LAN peer discovery, approval-gated P2P file streaming,
// temporary browser share links, and LAN group/direct chat.
type Engine struct {
	mu           sync.Mutex
	cfg          Config
	peerID       string
	lanIP        string
	httpPort     int
	running      bool
	httpSrv      *http.Server
	httpLn       net.Listener
	udpConn      *net.UDPConn
	stopCh       chan struct{}
	peers        map[string]Peer
	offers       map[string]*PendingOffer
	shares       map[string]*WebShareLink
	history      []TransferRecord
	chats        []ChatMessage
	seenChatIDs  map[string]bool
	directClient *http.Client
	uploadClient *http.Client
}

// directHTTPClient always bypasses system/env HTTP proxies so LAN requests never leak to remote proxies.
func directHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

// NewEngine creates a stopped LAN transfer & chat engine.
func NewEngine(cfg Config) *Engine {
	if strings.TrimSpace(cfg.DeviceName) == "" {
		if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			cfg.DeviceName = h
		} else {
			cfg.DeviceName = "MCore 设备"
		}
	}
	if strings.TrimSpace(cfg.ReceiveDir) == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cfg.ReceiveDir = filepath.Join(home, "Downloads", "MCore-Share")
		} else {
			cfg.ReceiveDir = filepath.Join(os.TempDir(), "MCore-Share")
		}
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = fmt.Sprintf(":%d", DefaultTransferPort)
	}
	if cfg.DiscoveryPort == 0 {
		cfg.DiscoveryPort = DefaultDiscoveryPort
	}
	return &Engine{
		cfg:          cfg,
		peerID:       randomHex(8),
		lanIP:        LocalLANIP(),
		peers:        map[string]Peer{},
		offers:       map[string]*PendingOffer{},
		shares:       map[string]*WebShareLink{},
		seenChatIDs:  map[string]bool{},
		directClient: directHTTPClient(15 * time.Second),
		uploadClient: directHTTPClient(30 * time.Minute),
	}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// LocalLANIP returns the best non-loopback IPv4 LAN address.
func LocalLANIP() string {
	if conn, err := net.DialTimeout("udp4", "192.0.2.1:80", 200*time.Millisecond); err == nil {
		defer conn.Close()
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil && !ua.IP.IsLoopback() {
			if ip4 := ua.IP.To4(); ip4 != nil {
				return ip4.String()
			}
		}
	}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, _ := iface.Addrs()
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP != nil {
					if ip4 := ipnet.IP.To4(); ip4 != nil && !ip4.IsLoopback() && !ip4.IsLinkLocalUnicast() {
						return ip4.String()
					}
				}
			}
		}
	}
	return "127.0.0.1"
}

func localBroadcastAddrs(port int) []*net.UDPAddr {
	seen := map[string]bool{}
	var out []*net.UDPAddr
	add := func(ip net.IP) {
		if ip == nil {
			return
		}
		key := fmt.Sprintf("%s:%d", ip.String(), port)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, &net.UDPAddr{IP: ip, Port: port})
	}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagBroadcast == 0 {
				continue
			}
			addrs, _ := iface.Addrs()
			for _, a := range addrs {
				ipnet, ok := a.(*net.IPNet);
				if !ok || ipnet.IP == nil {
					continue
				}
				ip4 := ipnet.IP.To4()
				if ip4 == nil || len(ipnet.Mask) != 4 {
					continue
				}
				bcast := make(net.IP, 4)
				for i := 0; i < 4; i++ {
					bcast[i] = ip4[i] | ^ipnet.Mask[i]
				}
				add(bcast)
			}
		}
	}
	add(net.IPv4bcast)
	return out
}

// Start launches the local HTTP transfer/chat server and optional UDP discovery beacon.
func (e *Engine) Start() error {
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return nil
	}
	ln, err := net.Listen("tcp4", e.cfg.ListenAddr)
	if err != nil {
		ln, err = net.Listen("tcp4", ":0")
		if err != nil {
			e.mu.Unlock()
			return fmt.Errorf("启动局域网快传端口失败: %w", err)
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/lan/ping", e.handlePing)
	mux.HandleFunc("/v1/lan/offer", e.handleOfferCreate)
	mux.HandleFunc("/v1/lan/offer/", e.handleOfferStatus)
	mux.HandleFunc("/v1/lan/upload/", e.handleUpload)
	mux.HandleFunc("/v1/lan/chat", e.handleChatReceive)
	mux.HandleFunc("/s/", e.handleWebShare)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}
	e.httpLn = ln
	e.httpSrv = srv
	e.httpPort = port
	e.lanIP = LocalLANIP()
	e.running = true
	stopCh := make(chan struct{})
	e.stopCh = stopCh
	discPort := e.cfg.DiscoveryPort
	e.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	if discPort > 0 {
		e.startDiscovery(discPort, stopCh)
	}
	e.notifyState()
	return nil
}

// Stop shuts down the HTTP server and UDP discovery goroutines cleanly.
func (e *Engine) Stop() {
	e.mu.Lock()
	if !e.running {
		e.mu.Unlock()
		return
	}
	e.running = false
	stopCh := e.stopCh
	srv := e.httpSrv
	ln := e.httpLn
	uc := e.udpConn
	e.stopCh = nil
	e.httpSrv = nil
	e.httpLn = nil
	e.udpConn = nil
	e.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if uc != nil {
		_ = uc.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	e.notifyState()
}

// PeerID returns this local instance's unique peer identifier.
func (e *Engine) PeerID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.peerID
}

// Running reports whether the LAN server is currently active.
func (e *Engine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

// Address returns this device's reachable LAN "ip:port".
func (e *Engine) Address() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.httpPort <= 0 {
		return ""
	}
	return fmt.Sprintf("%s:%d", e.lanIP, e.httpPort)
}

// LoopbackAddress returns "127.0.0.1:<port>" (useful for local tests).
func (e *Engine) LoopbackAddress() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.httpPort <= 0 {
		return ""
	}
	return fmt.Sprintf("127.0.0.1:%d", e.httpPort)
}

// DeviceName returns the currently broadcast local device nickname.
func (e *Engine) DeviceName() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.DeviceName
}

// SetDeviceName updates the display name broadcast to LAN peers and triggers an immediate beacon.
func (e *Engine) SetDeviceName(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	e.mu.Lock()
	e.cfg.DeviceName = name
	discPort := e.cfg.DiscoveryPort
	running := e.running
	e.mu.Unlock()
	if running && discPort > 0 {
		go e.sendDiscoveryBeaconOnce(discPort)
	}
	e.notifyState()
}

// ReceiveDir returns the current directory where accepted files are saved.
func (e *Engine) ReceiveDir() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.ReceiveDir
}

// SetReceiveDir updates the target directory for incoming transfers.
func (e *Engine) SetReceiveDir(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return
	}
	e.mu.Lock()
	e.cfg.ReceiveDir = dir
	e.mu.Unlock()
	e.notifyState()
}

func (e *Engine) notifyState() {
	e.mu.Lock()
	cb := e.cfg.OnStateChange
	e.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (e *Engine) startDiscovery(port int, stopCh <-chan struct{}) {
	listenConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port})
	if err == nil {
		e.mu.Lock()
		e.udpConn = listenConn
		e.mu.Unlock()
		go e.discoveryListenLoop(listenConn, stopCh)
	}
	go e.discoveryBroadcastLoop(port, stopCh)
}

func (e *Engine) discoveryListenLoop(conn *net.UDPConn, stopCh <-chan struct{}) {
	buf := make([]byte, 8192)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		raw := buf[:n]

		// Handle UDP broadcast LAN group chat packets.
		var chatPkt udpChatPacket
		if json.Unmarshal(raw, &chatPkt) == nil && chatPkt.Magic == "SGWAVE_LAN_CHAT_V1" && chatPkt.FromPeer != "" && strings.TrimSpace(chatPkt.Text) != "" {
			e.ingestChatMessage(ChatMessage{
				ID:       chatPkt.MsgID,
				Channel:  ChannelAll,
				FromPeer: chatPkt.FromPeer,
				FromName: chatPkt.FromName,
				FromAddr: fmt.Sprintf("%s:%d", src.IP.String(), chatPkt.HTTPPort),
				Text:     strings.TrimSpace(chatPkt.Text),
				Kind:     "text",
				At:       time.Now(),
			})
			continue
		}

		var pkt beaconPacket
		if json.Unmarshal(raw, &pkt) != nil || pkt.Magic != "SGWAVE_LAN_V1" || pkt.PeerID == "" || pkt.HTTPPort <= 0 {
			continue
		}
		e.mu.Lock()
		if pkt.PeerID == e.peerID {
			e.mu.Unlock()
			continue
		}
		addr := fmt.Sprintf("%s:%d", src.IP.String(), pkt.HTTPPort)
		prev, existed := e.peers[pkt.PeerID]
		e.peers[pkt.PeerID] = Peer{
			PeerID:   pkt.PeerID,
			Name:     pkt.Name,
			OS:       pkt.OS,
			Address:  addr,
			Version:  pkt.Version,
			Manual:   existed && prev.Manual,
			LastSeen: time.Now(),
		}
		changed := !existed || prev.Name != pkt.Name || prev.Address != addr
		e.mu.Unlock()
		if changed {
			e.notifyState()
		}
	}
}

func (e *Engine) sendDiscoveryBeaconOnce(port int) {
	e.mu.Lock()
	if !e.running || e.httpPort <= 0 {
		e.mu.Unlock()
		return
	}
	pkt := beaconPacket{
		Magic:    "SGWAVE_LAN_V1",
		PeerID:   e.peerID,
		Name:     e.cfg.DeviceName,
		OS:       runtime.GOOS,
		HTTPPort: e.httpPort,
		Version:  e.cfg.Version,
	}
	now := time.Now()
	pruned := false
	for id, p := range e.peers {
		if !p.Manual && now.Sub(p.LastSeen) > 14*time.Second {
			delete(e.peers, id)
			pruned = true
		}
	}
	e.mu.Unlock()
	if pruned {
		e.notifyState()
	}

	raw, _ := json.Marshal(pkt)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()
	for _, dst := range localBroadcastAddrs(port) {
		_, _ = conn.WriteToUDP(raw, dst)
	}
}

func (e *Engine) discoveryBroadcastLoop(port int, stopCh <-chan struct{}) {
	e.sendDiscoveryBeaconOnce(port)
	tk := time.NewTicker(2500 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-tk.C:
			e.sendDiscoveryBeaconOnce(port)
		}
	}
}

// Peers returns currently online LAN peers sorted by Name.
func (e *Engine) Peers() []Peer {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Peer, 0, len(e.peers))
	for _, p := range e.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// AddManualPeer connects directly to a colleague's "ip:port".
func (e *Engine) AddManualPeer(ctx context.Context, rawAddr string) (Peer, error) {
	addr := strings.TrimSpace(rawAddr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimRight(addr, "/")
	if addr == "" {
		return Peer{}, fmt.Errorf("请输入设备地址（如 192.168.1.20:42778）")
	}
	if !strings.Contains(addr, ":") {
		addr = fmt.Sprintf("%s:%d", addr, DefaultTransferPort)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://"+addr+"/v1/lan/ping", nil)
	if err != nil {
		return Peer{}, err
	}
	resp, err := e.directClient.Do(req)
	if err != nil {
		return Peer{}, fmt.Errorf("连接设备 %s 失败: %w", addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Peer{}, fmt.Errorf("设备 %s 返回 HTTP %d", addr, resp.StatusCode)
	}
	var info struct {
		PeerID  string `json:"peer_id"`
		Name    string `json:"name"`
		OS      string `json:"os"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16*1024)).Decode(&info); err != nil || info.PeerID == "" {
		return Peer{}, fmt.Errorf("设备响应格式无效")
	}
	p := Peer{
		PeerID:   info.PeerID,
		Name:     info.Name,
		OS:       info.OS,
		Address:  addr,
		Version:  info.Version,
		Manual:   true,
		LastSeen: time.Now(),
	}
	e.mu.Lock()
	e.peers[p.PeerID] = p
	e.mu.Unlock()
	e.notifyState()
	return p, nil
}

// ChatMessages returns recent LAN chat messages (oldest first for chat stream rendering).
func (e *Engine) ChatMessages() []ChatMessage {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]ChatMessage(nil), e.chats...)
}

func (e *Engine) ingestChatMessage(msg ChatMessage) {
	if strings.TrimSpace(msg.Text) == "" {
		return
	}
	e.mu.Lock()
	if msg.FromPeer == e.peerID && !msg.Self {
		e.mu.Unlock()
		return
	}
	if msg.ID == "" {
		msg.ID = "msg-" + randomHex(6)
	}
	if e.seenChatIDs[msg.ID] {
		e.mu.Unlock()
		return
	}
	e.seenChatIDs[msg.ID] = true
	if msg.At.IsZero() {
		msg.At = time.Now()
	}
	if msg.Kind == "" {
		msg.Kind = "text"
	}
	e.chats = append(e.chats, msg)
	if len(e.chats) > 300 {
		e.chats = e.chats[len(e.chats)-300:]
	}
	cb := e.cfg.OnChat
	e.mu.Unlock()

	e.notifyState()
	if !msg.Self && cb != nil {
		cb(msg)
	}
}

// SendDirectChat sends a 1v1 text message directly to a specific peer over LAN HTTP.
func (e *Engine) SendDirectChat(ctx context.Context, peer Peer, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	e.mu.Lock()
	fromPeer := e.peerID
	fromName := e.cfg.DeviceName
	fromAddr := fmt.Sprintf("%s:%d", e.lanIP, e.httpPort)
	e.mu.Unlock()

	msgID := "msg-" + randomHex(6)
	body, _ := json.Marshal(map[string]any{
		"id":        msgID,
		"scope":     "direct",
		"from_peer": fromPeer,
		"from_name": fromName,
		"from_addr": fromAddr,
		"text":      text,
	})
	base := "http://" + strings.TrimRight(peer.Address, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/lan/chat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.directClient.Do(req)
	if err != nil {
		return fmt.Errorf("发送消息给 %s 失败: %w", peer.Name, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("对方拒绝消息 (HTTP %d)", resp.StatusCode)
	}

	e.ingestChatMessage(ChatMessage{
		ID:       msgID,
		Channel:  peer.PeerID,
		FromPeer: fromPeer,
		FromName: fromName,
		FromAddr: fromAddr,
		Text:     text,
		Self:     true,
		Kind:     "text",
		At:       time.Now(),
	})
	return nil
}

// BroadcastChat sends a LAN group chat message to all online peers (via HTTP + UDP broadcast).
func (e *Engine) BroadcastChat(ctx context.Context, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	e.mu.Lock()
	fromPeer := e.peerID
	fromName := e.cfg.DeviceName
	fromAddr := fmt.Sprintf("%s:%d", e.lanIP, e.httpPort)
	httpPort := e.httpPort
	discPort := e.cfg.DiscoveryPort
	peers := make([]Peer, 0, len(e.peers))
	for _, p := range e.peers {
		peers = append(peers, p)
	}
	e.mu.Unlock()

	msgID := "msg-" + randomHex(6)
	// Record locally immediately.
	e.ingestChatMessage(ChatMessage{
		ID:       msgID,
		Channel:  ChannelAll,
		FromPeer: fromPeer,
		FromName: fromName,
		FromAddr: fromAddr,
		Text:     text,
		Self:     true,
		Kind:     "text",
		At:       time.Now(),
	})

	// Deliver reliably via HTTP to every discovered/manual peer.
	body, _ := json.Marshal(map[string]any{
		"id":        msgID,
		"scope":     ChannelAll,
		"from_peer": fromPeer,
		"from_name": fromName,
		"from_addr": fromAddr,
		"text":      text,
	})
	var wg sync.WaitGroup
	for _, item := range peers {
		p := item
		wg.Add(1)
		go func() {
			defer wg.Done()
			reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://"+strings.TrimRight(p.Address, "/")+"/v1/lan/chat", bytes.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if resp, err := e.directClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
	}

	// Also broadcast via UDP for any peers on the subnet not yet registered.
	if discPort > 0 && httpPort > 0 {
		pkt := udpChatPacket{
			Magic:    "SGWAVE_LAN_CHAT_V1",
			MsgID:    msgID,
			FromPeer: fromPeer,
			FromName: fromName,
			HTTPPort: httpPort,
			Text:     text,
		}
		if raw, err := json.Marshal(pkt); err == nil && len(raw) <= 6000 {
			if conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0}); err == nil {
				for _, dst := range localBroadcastAddrs(discPort) {
					_, _ = conn.WriteToUDP(raw, dst)
				}
				_ = conn.Close()
			}
		}
	}
	wg.Wait()
	return nil
}

// PendingOffers returns incoming transfer offers currently awaiting confirmation.
func (e *Engine) PendingOffers() []PendingOffer {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []PendingOffer
	for _, off := range e.offers {
		if off.Status == "pending" {
			cp := *off
			cp.Files = append([]FileMeta(nil), off.Files...)
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// AcceptOffer approves an incoming offer and issues a one-time upload token to the sender.
func (e *Engine) AcceptOffer(offerID string) error {
	e.mu.Lock()
	off, ok := e.offers[offerID]
	if !ok {
		e.mu.Unlock()
		return fmt.Errorf("未找到该传输请求")
	}
	if off.Status != "pending" {
		e.mu.Unlock()
		return nil
	}
	off.Status = "accepted"
	off.Token = randomHex(16)
	e.mu.Unlock()
	e.notifyState()
	return nil
}

// RejectOffer declines an incoming transfer request.
func (e *Engine) RejectOffer(offerID string) error {
	e.mu.Lock()
	off, ok := e.offers[offerID]
	if !ok {
		e.mu.Unlock()
		return fmt.Errorf("未找到该传输请求")
	}
	off.Status = "rejected"
	e.mu.Unlock()
	e.notifyState()
	return nil
}

// History returns recent LAN send/receive transfer records (newest first).
func (e *Engine) History() []TransferRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]TransferRecord(nil), e.history...)
}

func (e *Engine) appendHistoryLocked(rec TransferRecord) {
	if rec.ID == "" {
		rec.ID = randomHex(6)
	}
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	e.history = append([]TransferRecord{rec}, e.history...)
	if len(e.history) > 100 {
		e.history = e.history[:100]
	}
}

// CreateWebShare publishes a local file as a temporary LAN browser link (with optional PIN).
func (e *Engine) CreateWebShare(filePath, pin string) (WebShareLink, error) {
	cleanPath := strings.TrimSpace(filePath)
	info, err := os.Stat(cleanPath)
	if err != nil || info.IsDir() {
		return WebShareLink{}, fmt.Errorf("请选择有效的本地文件")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.running || e.httpPort <= 0 {
		return WebShareLink{}, fmt.Errorf("局域网快传服务尚未启动")
	}
	tok := randomHex(6)
	link := &WebShareLink{
		Token:     tok,
		URL:       fmt.Sprintf("http://%s:%d/s/%s", e.lanIP, e.httpPort, tok),
		FileName:  filepath.Base(cleanPath),
		FilePath:  cleanPath,
		Size:      info.Size(),
		PIN:       strings.TrimSpace(pin),
		CreatedAt: time.Now(),
	}
	e.shares[tok] = link
	cp := *link
	go e.notifyState()
	return cp, nil
}

// RevokeWebShare immediately disables a shared LAN browser download link.
func (e *Engine) RevokeWebShare(token string) {
	e.mu.Lock()
	delete(e.shares, token)
	e.mu.Unlock()
	e.notifyState()
}

// WebShares returns all active local browser share links sorted newest first.
func (e *Engine) WebShares() []WebShareLink {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]WebShareLink, 0, len(e.shares))
	for _, s := range e.shares {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// SendFiles offers files to peer, waits for approval, and streams them with SHA-256 verification.
func (e *Engine) SendFiles(ctx context.Context, peer Peer, filePaths []string, onProgress func(stage string, sent, total int64)) error {
	if len(filePaths) == 0 {
		return fmt.Errorf("请先选择要发送的文件")
	}
	if len(filePaths) > maxOfferFileCount {
		return fmt.Errorf("单次最多发送 %d 个文件", maxOfferFileCount)
	}

	var metas []FileMeta
	var cleanPaths []string
	var grandTotal int64
	for _, p := range filePaths {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			return fmt.Errorf("无效文件: %s", p)
		}
		if info.Size() > maxTransferBytes {
			return fmt.Errorf("文件过大（超过 2 GB 限制）: %s", filepath.Base(p))
		}
		if onProgress != nil {
			onProgress("正在计算校验值 "+filepath.Base(p)+"…", 0, info.Size())
		}
		sum, err := hashFileSHA256(p)
		if err != nil {
			return err
		}
		metas = append(metas, FileMeta{
			Name:   filepath.Base(p),
			Size:   info.Size(),
			SHA256: sum,
		})
		cleanPaths = append(cleanPaths, p)
		grandTotal += info.Size()
	}

	e.mu.Lock()
	fromPeer := e.peerID
	fromName := e.cfg.DeviceName
	fromAddr := fmt.Sprintf("%s:%d", e.lanIP, e.httpPort)
	e.mu.Unlock()

	offerBody, _ := json.Marshal(map[string]any{
		"from_peer": fromPeer,
		"from_name": fromName,
		"from_addr": fromAddr,
		"files":     metas,
	})
	base := "http://" + strings.TrimRight(peer.Address, "/")
	if onProgress != nil {
		onProgress("等待 "+peer.Name+" 确认接收…", 0, grandTotal)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/lan/offer", bytes.NewReader(offerBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.directClient.Do(req)
	if err != nil {
		return fmt.Errorf("发送传输请求失败: %w", err)
	}
	var offerResp struct {
		OfferID string `json:"offer_id"`
		Error   string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16*1024)).Decode(&offerResp)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || offerResp.OfferID == "" {
		return fmt.Errorf("对方拒绝接收请求: HTTP %d %s", resp.StatusCode, offerResp.Error)
	}

	// Poll status until recipient accepts or rejects (up to 90s).
	var uploadToken string
	deadline := time.Now().Add(90 * time.Second)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待对方确认超时")
		}
		stReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/lan/offer/"+url.PathEscape(offerResp.OfferID)+"/status", nil)
		if err != nil {
			return err
		}
		stResp, err := e.directClient.Do(stReq)
		if err != nil {
			return fmt.Errorf("查询确认状态失败: %w", err)
		}
		var st struct {
			Status string `json:"status"`
			Token  string `json:"token"`
		}
		_ = json.NewDecoder(io.LimitReader(stResp.Body, 16*1024)).Decode(&st)
		_ = stResp.Body.Close()
		if st.Status == "accepted" && st.Token != "" {
			uploadToken = st.Token
			break
		}
		if st.Status == "rejected" {
			e.mu.Lock()
			for _, m := range metas {
				e.appendHistoryLocked(TransferRecord{
					Direction: "send",
					PeerID:    peer.PeerID,
					PeerName:  peer.Name,
					FileName:  m.Name,
					Size:      m.Size,
					Status:    "rejected",
				})
			}
			e.mu.Unlock()
			e.notifyState()
			return fmt.Errorf("%s 拒绝了文件接收请求", peer.Name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}

	var sentTotal int64
	for idx, path := range cleanPaths {
		meta := metas[idx]
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		pr := &progressReader{
			r: f,
			onRead: func(delta int64) {
				sentTotal += delta
				if onProgress != nil {
					onProgress("正在发送 "+meta.Name, sentTotal, grandTotal)
				}
			},
		}
		u := fmt.Sprintf("%s/v1/lan/upload/%s/%d?token=%s", base, url.PathEscape(offerResp.OfferID), idx, url.QueryEscape(uploadToken))
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPut, u, pr)
		if err != nil {
			_ = f.Close()
			return err
		}
		upReq.ContentLength = meta.Size
		upResp, err := e.uploadClient.Do(upReq)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("传输 %s 失败: %w", meta.Name, err)
		}
		body, _ := io.ReadAll(io.LimitReader(upResp.Body, 4096))
		_ = upResp.Body.Close()
		if upResp.StatusCode != http.StatusOK {
			return fmt.Errorf("对方保存 %s 失败 (HTTP %d): %s", meta.Name, upResp.StatusCode, strings.TrimSpace(string(body)))
		}
		e.mu.Lock()
		e.appendHistoryLocked(TransferRecord{
			Direction: "send",
			PeerID:    peer.PeerID,
			PeerName:  peer.Name,
			FileName:  meta.Name,
			LocalPath: path,
			Size:      meta.Size,
			Status:    "done",
		})
		e.mu.Unlock()
		e.ingestChatMessage(ChatMessage{
			ID:       "file-send-" + randomHex(6),
			Channel:  peer.PeerID,
			FromPeer: fromPeer,
			FromName: fromName,
			Text:     fmt.Sprintf("已发送文件：%s（%s）", meta.Name, FormatBytes(meta.Size)),
			Self:     true,
			Kind:     "file",
			At:       time.Now(),
		})
	}
	e.notifyState()
	return nil
}

type progressReader struct {
	r      io.Reader
	onRead func(int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 && p.onRead != nil {
		p.onRead(int64(n))
	}
	return n, err
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// --- HTTP Handlers ---

func (e *Engine) handlePing(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	resp := map[string]any{
		"peer_id":   e.peerID,
		"name":      e.cfg.DeviceName,
		"os":        runtime.GOOS,
		"http_port": e.httpPort,
		"version":   e.cfg.Version,
	}
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (e *Engine) handleChatReceive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID       string `json:"id"`
		Scope    string `json:"scope"` // "all" or "direct"
		FromPeer string `json:"from_peer"`
		FromName string `json:"from_name"`
		FromAddr string `json:"from_addr"`
		Text     string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil || strings.TrimSpace(req.Text) == "" {
		http.Error(w, `{"error":"invalid chat message"}`, http.StatusBadRequest)
		return
	}
	channel := ChannelAll
	if req.Scope == "direct" && req.FromPeer != "" {
		channel = req.FromPeer
	}
	fromName := strings.TrimSpace(req.FromName)
	if fromName == "" {
		fromName = r.RemoteAddr
	}
	// Remember sender as a peer if they included a valid address.
	if req.FromPeer != "" && req.FromAddr != "" {
		e.mu.Lock()
		if req.FromPeer != e.peerID {
			if _, ok := e.peers[req.FromPeer]; !ok {
				e.peers[req.FromPeer] = Peer{
					PeerID:   req.FromPeer,
					Name:     fromName,
					Address:  req.FromAddr,
					Manual:   true,
					LastSeen: time.Now(),
				}
			}
		}
		e.mu.Unlock()
	}

	e.ingestChatMessage(ChatMessage{
		ID:       req.ID,
		Channel:  channel,
		FromPeer: req.FromPeer,
		FromName: fromName,
		FromAddr: req.FromAddr,
		Text:     strings.TrimSpace(req.Text),
		Kind:     "text",
		At:       time.Now(),
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (e *Engine) handleOfferCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		FromPeer string     `json:"from_peer"`
		FromName string     `json:"from_name"`
		FromAddr string     `json:"from_addr"`
		Files    []FileMeta `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&req); err != nil || len(req.Files) == 0 {
		http.Error(w, `{"error":"invalid offer"}`, http.StatusBadRequest)
		return
	}
	if len(req.Files) > maxOfferFileCount {
		http.Error(w, `{"error":"too many files"}`, http.StatusBadRequest)
		return
	}
	cleanFiles := make([]FileMeta, 0, len(req.Files))
	for _, f := range req.Files {
		name := sanitizeSafeFilename(f.Name)
		if name == "" || f.Size < 0 || f.Size > maxTransferBytes {
			http.Error(w, `{"error":"invalid file metadata"}`, http.StatusBadRequest)
			return
		}
		cleanFiles = append(cleanFiles, FileMeta{
			Name:   name,
			Size:   f.Size,
			SHA256: strings.ToLower(strings.TrimSpace(f.SHA256)),
		})
	}
	fromName := strings.TrimSpace(req.FromName)
	if fromName == "" {
		fromName = r.RemoteAddr
	}
	off := &PendingOffer{
		OfferID:   "off-" + randomHex(6),
		FromPeer:  req.FromPeer,
		FromName:  fromName,
		FromAddr:  req.FromAddr,
		Files:     cleanFiles,
		Status:    "pending",
		CreatedAt: time.Now(),
	}
	e.mu.Lock()
	e.offers[off.OfferID] = off
	onOffer := e.cfg.OnOffer
	cp := *off
	cp.Files = append([]FileMeta(nil), off.Files...)
	e.mu.Unlock()

	e.notifyState()
	if onOffer != nil {
		onOffer(cp)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"offer_id": off.OfferID})
}

func (e *Engine) handleOfferStatus(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/v1/lan/offer/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 || parts[1] != "status" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	offerID := parts[0]
	e.mu.Lock()
	off, ok := e.offers[offerID]
	var status, token string
	if ok {
		status = off.Status
		if status == "accepted" {
			token = off.Token
		}
	}
	e.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status,
		"token":  token,
	})
}

func (e *Engine) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/v1/lan/upload/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	offerID := parts[0]
	idx, err := strconv.Atoi(parts[1])
	if err != nil || idx < 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(r.URL.Query().Get("token"))

	e.mu.Lock()
	off, ok := e.offers[offerID]
	if !ok || off.Status != "accepted" || off.Token == "" || token != off.Token || idx >= len(off.Files) {
		e.mu.Unlock()
		http.Error(w, "unauthorized or invalid offer", http.StatusForbidden)
		return
	}
	meta := off.Files[idx]
	fromPeer := off.FromPeer
	fromName := off.FromName
	recvDir := e.cfg.ReceiveDir
	e.mu.Unlock()

	if err := os.MkdirAll(recvDir, 0o755); err != nil {
		http.Error(w, "failed to create receive dir", http.StatusInternalServerError)
		return
	}
	finalPath := uniqueTargetPath(recvDir, meta.Name)
	partPath := finalPath + ".part"
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		http.Error(w, "failed to open file", http.StatusInternalServerError)
		return
	}
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(r.Body, maxTransferBytes+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || written > maxTransferBytes {
		_ = os.Remove(partPath)
		http.Error(w, "stream write error", http.StatusBadRequest)
		return
	}
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if meta.SHA256 != "" && actualSHA != meta.SHA256 {
		_ = os.Remove(partPath)
		http.Error(w, "sha256 mismatch", http.StatusBadRequest)
		return
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		http.Error(w, "rename failed", http.StatusInternalServerError)
		return
	}

	e.mu.Lock()
	e.appendHistoryLocked(TransferRecord{
		Direction: "receive",
		PeerID:    fromPeer,
		PeerName:  fromName,
		FileName:  filepath.Base(finalPath),
		LocalPath: finalPath,
		Size:      written,
		Status:    "done",
	})
	if off, ok := e.offers[offerID]; ok && idx == len(off.Files)-1 {
		off.Status = "completed"
	}
	e.mu.Unlock()

	if fromPeer != "" {
		e.ingestChatMessage(ChatMessage{
			ID:       "file-recv-" + randomHex(6),
			Channel:  fromPeer,
			FromPeer: fromPeer,
			FromName: fromName,
			Text:     fmt.Sprintf("收到文件：%s（%s）", filepath.Base(finalPath), FormatBytes(written)),
			Kind:     "file",
			At:       time.Now(),
		})
	} else {
		e.notifyState()
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"saved":  filepath.Base(finalPath),
		"bytes":  written,
		"sha256": actualSHA,
	})
}

func (e *Engine) handleWebShare(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/s/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	tok := parts[0]
	isDownload := len(parts) == 2 && parts[1] == "download"

	e.mu.Lock()
	sh, ok := e.shares[tok]
	var snap WebShareLink
	if ok {
		snap = *sh
	}
	e.mu.Unlock()
	if !ok {
		http.Error(w, "分享链接不存在或已失效", http.StatusNotFound)
		return
	}

	if isDownload {
		if snap.PIN != "" && strings.TrimSpace(r.URL.Query().Get("pin")) != snap.PIN {
			http.Error(w, "取件码错误", http.StatusForbidden)
			return
		}
		f, err := os.Open(snap.FilePath)
		if err != nil {
			http.Error(w, "源文件不可读取", http.StatusGone)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", snap.FileName))
		w.Header().Set("Content-Length", strconv.FormatInt(snap.Size, 10))
		_, _ = io.Copy(w, f)

		e.mu.Lock()
		if cur, exists := e.shares[tok]; exists {
			cur.Downloads++
		}
		e.mu.Unlock()
		e.notifyState()
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	pinInput := ""
	if snap.PIN != "" {
		pinInput = `<label style="display:block;margin:12px 0;font-size:13px;color:#555">取件码：<input name="pin" required style="padding:6px 10px;border:1px solid #ccc;border-radius:6px;width:120px" placeholder="4位取件码"></label>`
	}
	page := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>MCore 局域网快传 - %s</title></head>
<body style="font-family:system-ui,-apple-system,sans-serif;background:#f7f8fa;color:#111;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0">
<main style="background:#fff;border:1px solid #e5e7eb;border-radius:14px;padding:28px 32px;max-width:440px;width:90%%;box-shadow:0 8px 24px rgba(0,0,0,.06)">
<div style="font-size:12px;color:#4f46e5;font-weight:700;letter-spacing:.08em">MCore 局域网快传</div>
<h2 style="margin:8px 0 6px;font-size:18px;word-break:break-all">%s</h2>
<p style="margin:0 0 18px;font-size:13px;color:#6b7280">文件大小：%s</p>
<form method="GET" action="/s/%s/download">
%s
<button type="submit" style="width:100%%;padding:10px 16px;border:none;border-radius:8px;background:#111827;color:#fff;font-size:14px;font-weight:600;cursor:pointer">下载文件</button>
</form></main></body></html>`,
		html.EscapeString(snap.FileName),
		html.EscapeString(snap.FileName),
		FormatBytes(snap.Size),
		url.PathEscape(snap.Token),
		pinInput,
	)
	_, _ = w.Write([]byte(page))
}

func sanitizeSafeFilename(name string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	base = strings.Trim(base, " .")
	if base == "" || base == "." || base == ".." {
		return ""
	}
	return base
}

func uniqueTargetPath(dir, name string) string {
	cand := filepath.Join(dir, name)
	if _, err := os.Stat(cand); os.IsNotExist(err) {
		return cand
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%s%s", stem, randomHex(3), ext))
}

// FormatBytes formats byte counts cleanly for UI display.
func FormatBytes(n int64) string {
	switch {
	case n >= 1024*1024*1024:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*1024*1024))
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
