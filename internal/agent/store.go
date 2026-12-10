package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Session stores one persisted AI chat & code editing conversation locally (no login required).
type Session struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Messages  []Message `json:"messages"`
	UpdatedAt time.Time `json:"updated_at"`
}

func sessionsPath(homeDir string) string {
	return filepath.Join(homeDir, "chat_sessions.json")
}

// LoadSessions reads persisted chat sessions sorted newest-first.
func LoadSessions(homeDir string) []Session {
	raw, err := os.ReadFile(sessionsPath(homeDir))
	if err != nil {
		return nil
	}
	var list []Session
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	return list
}

// SaveSessions atomically persists chat sessions to <homeDir>/chat_sessions.json.
func SaveSessions(homeDir string, list []Session) error {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	if len(list) > 50 {
		list = list[:50]
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	path := sessionsPath(homeDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
