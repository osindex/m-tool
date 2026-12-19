// Package sysproxy owns only settings changed by this client. A durable snapshot
// is written before enabling the proxy and removed only after restoration.
package sysproxy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

type Backend interface {
	Snapshot() (json.RawMessage, error)
	Enable(addr string, bypassDomains []string) error
	EnablePAC(string) error
	Restore(json.RawMessage) error
}
type Manager struct {
	mu      sync.Mutex
	path    string
	backend Backend
	active  bool
}

func New(path string) *Manager  { return &Manager{path: path, backend: platformBackend()} }
func (m *Manager) Active() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.active }

// BackupSummary returns a short human-readable summary of the backed-up previous OS proxy
// snapshot (if any), e.g. "127.0.0.1:7897" or "PAC: http://...".
func (m *Manager) BackupSummary() string {
	m.mu.Lock()
	p := m.path
	m.mu.Unlock()
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		return ""
	}
	var snap struct {
		Flags   uint32 `json:"flags"`
		Server  string `json:"server"`
		AutoURL string `json:"auto_url"`
	}
	if json.Unmarshal(raw, &snap) == nil {
		if snap.Server != "" && snap.AutoURL != "" {
			return snap.Server + " / PAC"
		}
		if snap.Server != "" {
			return snap.Server
		}
		if snap.AutoURL != "" {
			return "PAC: " + snap.AutoURL
		}
	}
	return "系统原有直连配置"
}

// Enable sets a fixed global proxy; EnablePAC installs a PAC URL so only
// non-mainland destinations use the proxy. Both snapshot original settings once
// and support live in-place switching between Global and PAC without losing the original backup.
func (m *Manager) Enable(addr string) error {
	return m.EnableWithBypass(addr, nil)
}
func (m *Manager) EnableWithBypass(addr string, bypassDomains []string) error {
	return m.apply(func() error { return m.backend.Enable(addr, bypassDomains) })
}
func (m *Manager) EnablePAC(url string) error {
	return m.apply(func() error { return m.backend.EnablePAC(url) })
}
func (m *Manager) apply(enable func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Live mode switch (e.g. Global <-> PAC) while already active: keep original snapshot file untouched!
	if m.active {
		return enable()
	}

	// If a valid durable backup snapshot already exists on disk (e.g. after an unexpected crash),
	// preserve that original pre-MCore snapshot instead of blocking mode switches; reject corrupt/truncated snapshots.
	if existing, err := os.ReadFile(m.path); err == nil {
		if len(existing) == 0 || !json.Valid(existing) {
			return errors.New("存在损坏的代理快照文件，请先检查或清理 system-proxy.json 后重试")
		}
		if err = enable(); err != nil {
			restoreErr := m.backend.Restore(existing)
			return errors.Join(err, restoreErr)
		}
		m.active = true
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}

	saved, err := m.backend.Snapshot()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(m.path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(m.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(saved)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(m.path)
		return err
	}
	if err = enable(); err != nil {
		restoreErr := m.backend.Restore(saved)
		if restoreErr == nil {
			os.Remove(m.path)
		}
		return errors.Join(err, restoreErr)
	}
	m.active = true
	return nil
}
func (m *Manager) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved, err := os.ReadFile(m.path)
	if os.IsNotExist(err) {
		m.active = false
		return nil
	}
	if err != nil {
		return err
	}
	if err = m.backend.Restore(saved); err != nil {
		return err
	}
	if err = os.Remove(m.path); err != nil {
		return err
	}
	m.active = false
	return nil
}
