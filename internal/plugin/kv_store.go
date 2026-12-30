package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// KVStore provides an isolated, thread-safe, pure-Go JSON key-value store per plugin.
type KVStore interface {
	SetKV(scopeKey, key string, val any) error
	GetKV(scopeKey, key string, dst any) (bool, error)
	ListKV(scopeKey string) (map[string]json.RawMessage, error)
	DeleteKV(scopeKey, key string) error
}

type fileKVStore struct {
	mu   sync.Mutex
	path string
}

func newFileKVStore(dataDir string) *fileKVStore {
	return &fileKVStore{
		path: filepath.Join(dataDir, "kv.json"),
	}
}

func (s *fileKVStore) loadLocked() (map[string]map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]map[string]json.RawMessage{}, nil
		}
		return nil, err
	}
	var data map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &data); err != nil {
		// Preserve corrupt kv.json as a backup instead of silently wiping it on next write.
		_ = os.WriteFile(s.path+".corrupt", raw, 0o600)
		return map[string]map[string]json.RawMessage{}, nil
	}
	if data == nil {
		data = map[string]map[string]json.RawMessage{}
	}
	return data, nil
}

func (s *fileKVStore) saveLocked(data map[string]map[string]json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *fileKVStore) SetKV(scopeKey, key string, val any) error {
	scopeKey = strings.TrimSpace(scopeKey)
	key = strings.TrimSpace(key)
	if scopeKey == "" || key == "" {
		return fmt.Errorf("scope 和 key 不能为空")
	}
	if len(key) > 128 {
		return fmt.Errorf("key 长度不能超过 128 字符")
	}
	encoded, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.loadLocked()
	if err != nil {
		return err
	}
	if data[scopeKey] == nil {
		data[scopeKey] = map[string]json.RawMessage{}
	}
	data[scopeKey][key] = json.RawMessage(encoded)
	return s.saveLocked(data)
}

func (s *fileKVStore) GetKV(scopeKey, key string, dst any) (bool, error) {
	scopeKey = strings.TrimSpace(scopeKey)
	key = strings.TrimSpace(key)
	if scopeKey == "" || key == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	bucket := data[scopeKey]
	if bucket == nil {
		return false, nil
	}
	raw, ok := bucket[key]
	if !ok {
		return false, nil
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *fileKVStore) ListKV(scopeKey string) (map[string]json.RawMessage, error) {
	scopeKey = strings.TrimSpace(scopeKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	bucket := data[scopeKey]
	out := make(map[string]json.RawMessage, len(bucket))
	for k, v := range bucket {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out, nil
}

func (s *fileKVStore) DeleteKV(scopeKey, key string) error {
	scopeKey = strings.TrimSpace(scopeKey)
	key = strings.TrimSpace(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := s.loadLocked()
	if err != nil {
		return err
	}
	if bucket := data[scopeKey]; bucket != nil {
		delete(bucket, key)
	}
	return s.saveLocked(data)
}
