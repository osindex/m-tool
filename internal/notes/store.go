package notes

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Note represents a single locally stored quick note containing text and/or attached images.
type Note struct {
	ID        string   `json:"id"`
	Text      string   `json:"text"`
	Images    []string `json:"images,omitempty"` // local file paths under <homeDir>/notes/images
	Pinned    bool     `json:"pinned,omitempty"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

// Store manages pure-local persistence of quick notes and pasted images under <homeDir>/notes/.
type Store struct {
	homeDir string
}

// NewStore creates a local notes store anchored at <homeDir>/notes.
func NewStore(homeDir string) *Store {
	return &Store{homeDir: homeDir}
}

// Dir returns <homeDir>/notes.
func (s *Store) Dir() string {
	return filepath.Join(s.homeDir, "notes")
}

// ImagesDir returns <homeDir>/notes/images.
func (s *Store) ImagesDir() string {
	return filepath.Join(s.Dir(), "images")
}

func (s *Store) indexPath() string {
	return filepath.Join(s.Dir(), "notes.json")
}

// Load reads all saved notes sorted with pinned notes first, then newest updated/created first.
func (s *Store) Load() ([]Note, error) {
	raw, err := os.ReadFile(s.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var list []Note
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	sortNotes(list)
	return list, nil
}

// Save atomically persists the notes index to <homeDir>/notes/notes.json.
func (s *Store) Save(list []Note) error {
	if err := os.MkdirAll(s.Dir(), 0o700); err != nil {
		return err
	}
	sortNotes(list)
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.indexPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.indexPath())
}

// SaveImageBytes stores raw PNG image bytes locally under <homeDir>/notes/images/ and returns the saved path.
func (s *Store) SaveImageBytes(pngBytes []byte) (string, error) {
	if len(pngBytes) == 0 {
		return "", fmt.Errorf("图片内容为空")
	}
	if err := os.MkdirAll(s.ImagesDir(), 0o700); err != nil {
		return "", err
	}
	name := fmt.Sprintf("note-%d.png", time.Now().UnixNano())
	dst := filepath.Join(s.ImagesDir(), name)
	if err := os.WriteFile(dst, pngBytes, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}

// ImportImageFile copies an image file into <homeDir>/notes/images/ so notes remain self-contained locally.
func (s *Store) ImportImageFile(srcPath string) (string, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return "", fmt.Errorf("图片路径为空")
	}
	if !IsImagePath(srcPath) {
		return "", fmt.Errorf("不支持的图片格式: %s", filepath.Ext(srcPath))
	}
	if err := os.MkdirAll(s.ImagesDir(), 0o700); err != nil {
		return "", err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	ext := strings.ToLower(filepath.Ext(srcPath))
	if ext == "" {
		ext = ".png"
	}
	dst := filepath.Join(s.ImagesDir(), fmt.Sprintf("note-%d%s", time.Now().UnixNano(), ext))
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return dst, nil
}

// IsImagePath reports whether path has a common raster image file extension.
func IsImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		return true
	default:
		return false
	}
}

// Add appends a new note (text and/or images) and persists it locally.
func (s *Store) Add(text string, images []string) (Note, []Note, error) {
	text = strings.TrimSpace(text)
	cleanImgs := make([]string, 0, len(images))
	for _, img := range images {
		if p := strings.TrimSpace(img); p != "" {
			cleanImgs = append(cleanImgs, p)
		}
	}
	if text == "" && len(cleanImgs) == 0 {
		return Note{}, nil, fmt.Errorf("请输入文字或粘贴图片后再保存")
	}
	list, err := s.Load()
	if err != nil {
		return Note{}, nil, err
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	n := Note{
		ID:        fmt.Sprintf("n-%d", time.Now().UnixNano()),
		Text:      text,
		Images:    cleanImgs,
		CreatedAt: now,
		UpdatedAt: now,
	}
	list = append([]Note{n}, list...)
	if err := s.Save(list); err != nil {
		return Note{}, nil, err
	}
	return n, list, nil
}

// UpdateText modifies an existing note's text content and persists it.
func (s *Store) UpdateText(id, text string) ([]Note, error) {
	list, err := s.Load()
	if err != nil {
		return nil, err
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	found := false
	for i := range list {
		if list[i].ID == id {
			list[i].Text = strings.TrimSpace(text)
			list[i].UpdatedAt = now
			found = true
			break
		}
	}
	if !found {
		return list, fmt.Errorf("未找到记事 %s", id)
	}
	if err := s.Save(list); err != nil {
		return nil, err
	}
	return list, nil
}

// TogglePin flips the pinned state of a note and persists it.
func (s *Store) TogglePin(id string) ([]Note, error) {
	list, err := s.Load()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			list[i].Pinned = !list[i].Pinned
			break
		}
	}
	if err := s.Save(list); err != nil {
		return nil, err
	}
	return list, nil
}

// Delete removes a note and deletes any image files stored exclusively inside <homeDir>/notes/images/.
func (s *Store) Delete(id string) ([]Note, error) {
	list, err := s.Load()
	if err != nil {
		return nil, err
	}
	next := make([]Note, 0, len(list))
	var removedImgs []string
	for _, n := range list {
		if n.ID == id {
			removedImgs = append(removedImgs, n.Images...)
			continue
		}
		next = append(next, n)
	}
	if err := s.Save(next); err != nil {
		return nil, err
	}

	// Clean up removed local images no longer referenced by any other note.
	inUse := map[string]bool{}
	for _, n := range next {
		for _, img := range n.Images {
			inUse[strings.ToLower(filepath.Clean(img))] = true
		}
	}
	imgRoot := strings.ToLower(filepath.Clean(s.ImagesDir())) + string(filepath.Separator)
	for _, img := range removedImgs {
		clean := filepath.Clean(img)
		key := strings.ToLower(clean)
		if !inUse[key] && strings.HasPrefix(key, imgRoot) {
			_ = os.Remove(clean)
		}
	}
	return next, nil
}

// Filter returns notes matching query (case-insensitive substring match against text & timestamps).
func Filter(list []Note, query string) []Note {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return list
	}
	out := make([]Note, 0, len(list))
	for _, n := range list {
		if strings.Contains(strings.ToLower(n.Text), q) ||
			strings.Contains(strings.ToLower(n.CreatedAt), q) {
			out = append(out, n)
		}
	}
	return out
}

func sortNotes(list []Note) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Pinned != list[j].Pinned {
			return list[i].Pinned
		}
		if list[i].CreatedAt != list[j].CreatedAt {
			return list[i].CreatedAt > list[j].CreatedAt
		}
		return list[i].ID > list[j].ID
	})
}
