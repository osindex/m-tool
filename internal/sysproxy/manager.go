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
	Clear() error
}

// ownershipAwareBackend is an optional extension allowing Restore() to avoid clobbering
// another proxy application that took over the OS system proxy while MCore was running.
type ownershipAwareBackend interface {
	RestorePreservingForeign(saved json.RawMessage, appliedGlobal, appliedPAC string) error
}

type Manager struct {
	mu            sync.Mutex
	path          string
	backend       Backend
	active        bool
	appliedGlobal string
	appliedPAC    string
}

func New(path string) *Manager  { return &Manager{path: path, backend: platformBackend()} }
func (m *Manager) Active() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.active }

// BackupSummary returns a short human-readable summary of the backed-up previous OS proxy
// snapshot (if any), only reporting proxy/PAC values that were actually enabled before MCore.
func (m *Manager) BackupSummary() string {
	m.mu.Lock()
	p := m.path
	m.mu.Unlock()
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		return ""
	}
	var snap struct {
		Flags   uint32 `json:"Flags"`
		Server  string `json:"Server"`
		AutoURL string `json:"AutoURL"`
	}
	if json.Unmarshal(raw, &snap) == nil && snap.Flags != 0 {
		hasProxy := (snap.Flags&2) != 0 && snap.Server != ""
		hasPAC := (snap.Flags&4) != 0 && snap.AutoURL != ""
		if hasProxy && hasPAC {
			return snap.Server + " / PAC"
		}
		if hasProxy {
			return snap.Server
		}
		if hasPAC {
			return "PAC: " + snap.AutoURL
		}
		return "系统原有直连配置"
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
	return m.apply(func() error { return m.backend.Enable(addr, bypassDomains) }, addr, "")
}
func (m *Manager) EnablePAC(url string) error {
	return m.apply(func() error { return m.backend.EnablePAC(url) }, "", url)
}
func (m *Manager) apply(enable func() error, globalAddr, pacURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Live mode switch (e.g. Global <-> PAC) while already active: keep original snapshot file untouched!
	if m.active {
		if err := enable(); err != nil {
			return err
		}
		m.appliedGlobal = globalAddr
		m.appliedPAC = pacURL
		return nil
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
		m.appliedGlobal = globalAddr
		m.appliedPAC = pacURL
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
	m.appliedGlobal = globalAddr
	m.appliedPAC = pacURL
	return nil
}
func (m *Manager) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved, err := os.ReadFile(m.path)
	if os.IsNotExist(err) {
		m.active = false
		m.appliedGlobal = ""
		m.appliedPAC = ""
		return nil
	}
	if err != nil {
		return err
	}
	if aware, ok := m.backend.(ownershipAwareBackend); ok {
		err = aware.RestorePreservingForeign(saved, m.appliedGlobal, m.appliedPAC)
	} else {
		err = m.backend.Restore(saved)
	}
	if err != nil {
		return err
	}
	if err = os.Remove(m.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.active = false
	m.appliedGlobal = ""
	m.appliedPAC = ""
	return nil
}

// Clear explicitly disables OS system proxy & deletes stale proxy/PAC entries (clean direct state),
// removing any leftover backup snapshot so other proxy applications can take over cleanly.
func (m *Manager) Clear() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.backend.Clear(); err != nil {
		return err
	}
	if err := os.Remove(m.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.active = false
	m.appliedGlobal = ""
	m.appliedPAC = ""
	return nil
}
