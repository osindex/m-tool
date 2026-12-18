package memory

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"mcore/internal/fsutil"
)

const (
	DefaultWebSyncPort = 19477
	webSyncConfigFile  = "web_sync.json"
	webSyncHeader      = "X-MCore-Web-Token"
	maxWebSyncBodySize = 2 * 1024 * 1024 // 2 MiB
)

var (
	reChromeExtOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)
	reMozExtOrigin    = regexp.MustCompile(`^moz-extension://[0-9a-fA-F-]{36}$`)
	reGenericExtOrig  = regexp.MustCompile(`^extension://[a-zA-Z0-9._-]{8,64}$`)
)

type webSyncDiskState struct {
	Token string `json:"token"`
}

// WebSyncServer exposes an isolated localhost-only HTTP bridge exclusively for the MCore Memo Chrome/Edge extension.
// Security invariants:
//   - Always binds 127.0.0.1:<port> (never 0.0.0.0) and verifies loopback RemoteAddr & Host header (anti-DNS-rebinding).
//   - Uses its own 256-bit token stored in <homeDir>/memory/web_sync.json (completely separate from CLI Mesh daemon.json).
//   - Strict Origin allowlist: ONLY well-formed browser extension origins or empty non-browser Origin.
//     Any http:// or https:// web Origin is immediately rejected with 403 to prevent web-page CSRF/probing.
//   - All synced web conversations default to MCPVisible=false inside Engine.IngestWebSync.
type WebSyncServer struct {
	engine *Engine

	lifecycleMu sync.Mutex // serializes Start / Stop transitions end-to-end
	mu          sync.Mutex // guards token, addr, port, running, onSync
	token       string
	port        int
	addr        string
	srv         *http.Server
	ln          net.Listener
	serveDone   chan struct{}
	running     bool
	onSync      func(ConversationRecord)
}

// NewWebSyncServer creates an isolated web-sync bridge bound to engine and loads/creates its dedicated token.
func NewWebSyncServer(engine *Engine) *WebSyncServer {
	s := &WebSyncServer{
		engine: engine,
		port:   DefaultWebSyncPort,
	}
	s.loadOrInitToken()
	return s
}

func (s *WebSyncServer) SetOnSync(fn func(ConversationRecord)) {
	s.mu.Lock()
	s.onSync = fn
	s.mu.Unlock()
}

func (s *WebSyncServer) loadOrInitToken() {
	if s.engine != nil {
		if root, err := os.OpenRoot(s.engine.homeDir); err == nil {
			if raw, exists, rerr := readBoundedRegularFile(root, filepath.Join("memory", webSyncConfigFile), 4096); rerr == nil && exists {
				var st webSyncDiskState
				if json.Unmarshal(raw, &st) == nil && len(strings.TrimSpace(st.Token)) >= 32 {
					s.token = strings.TrimSpace(st.Token)
				}
			}
			_ = root.Close()
		}
	}
	if s.token == "" {
		tok := randomHex(32) // 256-bit random hex token
		s.token = tok
		_ = s.persistTokenValue(tok)
	}
}

func (s *WebSyncServer) persistTokenValue(tok string) error {
	if s.engine == nil {
		return nil
	}
	s.engine.saveMu.Lock()
	defer s.engine.saveMu.Unlock()
	memDir, err := s.engine.ensureSafeMemoryDirLocked()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(webSyncDiskState{Token: tok}, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteSecretFileAtomic(filepath.Join(memDir, webSyncConfigFile), raw, 0o600)
}

// Token returns the current 256-bit web-sync pairing token.
func (s *WebSyncServer) Token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// RotateToken persists a brand-new 256-bit web-sync pairing token BEFORE committing it in memory.
func (s *WebSyncServer) RotateToken() (string, error) {
	newTok := randomHex(32)
	if err := s.persistTokenValue(newTok); err != nil {
		return s.Token(), err
	}
	s.mu.Lock()
	s.token = newTok
	s.mu.Unlock()
	return newTok, nil
}

// Addr returns the bound loopback address (e.g. "127.0.0.1:19477") when running, or "".
func (s *WebSyncServer) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return ""
	}
	return s.addr
}

// Running reports whether the web-sync HTTP bridge is actively listening.
func (s *WebSyncServer) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Start binds 127.0.0.1:<port> (port==0 picks an ephemeral port; invalid ports fall back to DefaultWebSyncPort).
func (s *WebSyncServer) Start(port int) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	if port != 0 && (port < 1024 || port > 65535) {
		port = DefaultWebSyncPort
	}
	s.mu.Lock()
	if s.running && s.port == port && port != 0 {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	s.stopLocked()

	bindAddr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return fmt.Errorf("监听本地扩展同步端口 %s 失败: %w", bindAddr, err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	actualAddr := ln.Addr().String()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/memory/web-ping", s.withSecurity(actualPort, s.handlePing))
	mux.HandleFunc("/v1/memory/web-sync", s.withSecurity(actualPort, s.handleSync))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	done := make(chan struct{})

	s.mu.Lock()
	s.port = actualPort
	s.addr = actualAddr
	s.ln = ln
	s.srv = srv
	s.serveDone = done
	s.running = true
	s.mu.Unlock()

	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	return nil
}

// Stop gracefully shuts down the isolated web-sync HTTP server, forcing closure on timeout.
func (s *WebSyncServer) Stop() error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.stopLocked()
}

func (s *WebSyncServer) stopLocked() error {
	s.mu.Lock()
	srv := s.srv
	ln := s.ln
	done := s.serveDone
	s.srv = nil
	s.ln = nil
	s.serveDone = nil
	s.addr = ""
	s.running = false
	s.mu.Unlock()

	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err := srv.Shutdown(ctx)
	cancel()
	if err != nil {
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(1 * time.Second):
		}
	}
	return err
}

func isAllowedExtensionOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true // non-browser client / curl / Go test
	}
	return reChromeExtOrigin.MatchString(origin) ||
		reMozExtOrigin.MatchString(origin) ||
		reGenericExtOrig.MatchString(origin)
}

func isAllowedLoopbackHost(hostHeader string, expectedPort int) bool {
	hostHeader = strings.TrimSpace(hostHeader)
	if hostHeader == "" {
		return false
	}
	h, portStr, err := net.SplitHostPort(hostHeader)
	if err != nil {
		return false
	}
	if portStr != fmt.Sprintf("%d", expectedPort) {
		return false
	}
	low := strings.ToLower(h)
	return low == "127.0.0.1" || low == "localhost" || low == "::1"
}

func (s *WebSyncServer) withSecurity(expectedPort int, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 1. Enforce strict loopback RemoteAddr + Host header (blocks DNS rebinding).
		rHost, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(rHost)
		if err != nil || ip == nil || !ip.IsLoopback() {
			http.Error(w, "forbidden remote", http.StatusForbidden)
			return
		}
		if !isAllowedLoopbackHost(r.Host, expectedPort) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}

		// 2. Enforce strict browser-extension Origin allowlist (blocks web CSRF).
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if !isAllowedExtensionOrigin(origin) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+webSyncHeader)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// 3. Require valid 256-bit pairing token via constant-time compare.
		got := strings.TrimSpace(r.Header.Get(webSyncHeader))
		want := s.Token()
		if len(got) == 0 || len(want) == 0 || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *WebSyncServer) handlePing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	var st SyncStats
	if s.engine != nil {
		st = s.engine.Stats()
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    true,
		"app":   "MCore",
		"stats": st,
	})
}

func (s *WebSyncServer) handleSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.engine == nil {
		http.Error(w, "memory engine unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebSyncBodySize)
	defer r.Body.Close()

	var payload WebSyncPayload
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&payload); err != nil {
		http.Error(w, "invalid json payload: "+err.Error(), http.StatusBadRequest)
		return
	}
	rec, changed, err := s.engine.IngestWebSync(payload)
	if err != nil {
		var valErr ValidationError
		if errors.As(err, &valErr) {
			http.Error(w, err.Error(), http.StatusBadRequest)
		} else {
			// Transient storage/lock/IO errors MUST return 500 so extension keeps item in offline queue!
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	if changed {
		s.mu.Lock()
		cb := s.onSync
		s.mu.Unlock()
		if cb != nil {
			cb(rec)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":          true,
		"id":          rec.ID,
		"source":      rec.Source,
		"changed":     changed,
		"mcp_visible": rec.MCPVisible,
	})
}
