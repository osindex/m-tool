package notes

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"mcore/internal/fsutil"
)

const maxNoteImageBytes = 25 * 1024 * 1024 // 25 MiB cap per local note image

// Note represents a single locally stored quick note containing text and/or attached images.
type Note struct {
	ID        string   `json:"id"`
	Text      string   `json:"text"`
	Images    []string `json:"images,omitempty"` // local file paths strictly under <homeDir>/notes/images
	Pinned    bool     `json:"pinned,omitempty"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

// Store manages pure-local persistence of quick notes and pasted images under <homeDir>/notes/.
type Store struct {
	mu      sync.Mutex
	homeDir string
}

// NewStore creates a local notes store anchored at an absolute, canonical <homeDir>/notes path
// (resolving Windows 8.3 short paths such as RUNNER~1 -> runneradmin consistently).
func NewStore(homeDir string) *Store {
	if abs, err := filepath.Abs(homeDir); err == nil {
		homeDir = abs
	}
	if realHome, err := filepath.EvalSymlinks(homeDir); err == nil {
		homeDir = realHome
	}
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

func isNetworkOrUNCPath(p string) bool {
	p = strings.TrimSpace(p)
	if len(p) < 2 {
		return false
	}
	// Reject all Windows UNC / network share prefixes including mixed separators (\\, //, \/, /\).
	c0, c1 := p[0], p[1]
	return (c0 == '\\' || c0 == '/') && (c1 == '\\' || c1 == '/')
}

func pathKey(p string) string {
	clean := filepath.Clean(p)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(clean)
	}
	return clean
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ResolveSafeImagePath validates that p is a regular local image file strictly inside <homeDir>/notes/images/
// (rejecting UNC/mixed-slash paths, symlinked roots or files, non-image extensions, and directory escapes).
func (s *Store) ResolveSafeImagePath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" || isNetworkOrUNCPath(p) || !IsImagePath(p) {
		return "", false
	}
	notesRoot, err := filepath.Abs(s.Dir())
	if err != nil {
		return "", false
	}
	// Never trust a symlinked notes/ or notes/images/ directory (prevents deleting external files).
	if ninfo, nerr := os.Lstat(notesRoot); nerr == nil {
		if ninfo.Mode()&os.ModeSymlink != 0 || !ninfo.IsDir() {
			return "", false
		}
	}
	imgRoot, err := filepath.Abs(s.ImagesDir())
	if err != nil {
		return "", false
	}
	if iinfo, ierr := os.Lstat(imgRoot); ierr != nil || iinfo.Mode()&os.ModeSymlink != 0 || !iinfo.IsDir() {
		return "", false
	}
	realRoot, err := filepath.EvalSymlinks(imgRoot)
	if err != nil {
		return "", false
	}

	// Only accept either an absolute path inside imgRoot or a single filename (never double-join a relative path with slashes).
	var absCand string
	if filepath.IsAbs(p) {
		absCand = filepath.Clean(p)
	} else {
		if strings.ContainsAny(p, `/\`) {
			return "", false
		}
		absCand = filepath.Join(imgRoot, p)
	}
	// Lexical containment BEFORE calling Lstat so no out-of-root path ever triggers OS filesystem/network probing.
	// Accept either imgRoot or canonical realRoot spelling (handles Windows 8.3 short names like RUNNER~1 vs runneradmin).
	isDirectChild := func(base, cand string) bool {
		rel, rerr := filepath.Rel(base, cand)
		return rerr == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) && !strings.ContainsAny(rel, `/\`)
	}
	if !isDirectChild(imgRoot, absCand) && !isDirectChild(realRoot, absCand) {
		return "", false
	}
	linfo, err := os.Lstat(absCand)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return "", false
	}
	realCand, err := filepath.EvalSymlinks(absCand)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(realRoot, realCand)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || strings.ContainsAny(rel, `/\`) {
		return "", false
	}
	return realCand, true
}

// Load reads all saved notes sorted with pinned notes first, then newest updated/created first.
func (s *Store) Load() ([]Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Store) loadLocked() ([]Note, error) {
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
	// Preserve existing references in the index (avoid permanent loss on transient FS errors);
	// strict ResolveSafeImagePath enforcement runs on preview, OpenPath, Add, and Delete.
	sortNotes(list)
	return list, nil
}

// Save atomically persists the notes index to <homeDir>/notes/notes.json.
func (s *Store) Save(list []Note) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(list)
}

func (s *Store) saveLocked(list []Note) error {
	if err := os.MkdirAll(s.Dir(), 0o700); err != nil {
		return err
	}
	sortNotes(list)
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(s.indexPath(), data, 0o600)
}

// SaveImageBytes stores raw PNG image bytes locally under <homeDir>/notes/images/ and returns the saved path.
func (s *Store) SaveImageBytes(pngBytes []byte) (string, error) {
	if len(pngBytes) == 0 {
		return "", fmt.Errorf("图片内容为空")
	}
	if len(pngBytes) > maxNoteImageBytes {
		return "", fmt.Errorf("图片超过 25MB 大小限制")
	}
	if err := os.MkdirAll(s.ImagesDir(), 0o700); err != nil {
		return "", err
	}
	name := fmt.Sprintf("note-%d-%s.png", time.Now().UnixNano(), randomHex(4))
	dst := filepath.Join(s.ImagesDir(), name)
	if err := os.WriteFile(dst, pngBytes, 0o600); err != nil {
		return "", err
	}
	return dst, nil
}

// ImportImageFile copies a local image file into <homeDir>/notes/images/ so notes remain self-contained locally.
func (s *Store) ImportImageFile(srcPath string) (string, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return "", fmt.Errorf("图片路径为空")
	}
	if isNetworkOrUNCPath(srcPath) {
		return "", fmt.Errorf("出于纯本地隐私保护，不支持导入网络/UNC 共享路径")
	}
	if !IsImagePath(srcPath) {
		return "", fmt.Errorf("不支持的图片格式: %s", filepath.Ext(srcPath))
	}
	info, err := os.Stat(srcPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("仅支持导入普通本地图片文件")
	}
	if info.Size() > maxNoteImageBytes {
		return "", fmt.Errorf("图片超过 25MB 大小限制")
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
	dst := filepath.Join(s.ImagesDir(), fmt.Sprintf("note-%d-%s%s", time.Now().UnixNano(), randomHex(4), ext))
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(out, io.LimitReader(in, maxNoteImageBytes+1))
	if err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", err
	}
	if n > maxNoteImageBytes {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", fmt.Errorf("图片超过 25MB 大小限制")
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return "", err
	}
	return dst, nil
}

// RemoveDraftImage safely deletes an unsaved draft image file if it lives strictly under <homeDir>/notes/images/
// and is not referenced by any persisted note.
func (s *Store) RemoveDraftImage(imgPath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	safe, ok := s.ResolveSafeImagePath(imgPath)
	if !ok {
		return
	}
	list, _ := s.loadLocked()
	targetKey := pathKey(safe)
	for _, n := range list {
		for _, img := range n.Images {
			if pathKey(img) == targetKey {
				return
			}
		}
	}
	_ = os.Remove(safe)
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

// Add appends a new note (text and/or verified local images) and persists it locally.
func (s *Store) Add(text string, images []string) (Note, []Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	text = strings.TrimSpace(text)
	cleanImgs := make([]string, 0, len(images))
	for _, img := range images {
		safe, ok := s.ResolveSafeImagePath(img)
		if !ok {
			return Note{}, nil, fmt.Errorf("附件图片 %q 校验失败或不在本地速记目录中，已取消保存以防丢失附件", filepath.Base(img))
		}
		cleanImgs = append(cleanImgs, safe)
	}
	if text == "" && len(cleanImgs) == 0 {
		return Note{}, nil, fmt.Errorf("请输入文字或粘贴图片后再保存")
	}
	list, err := s.loadLocked()
	if err != nil {
		return Note{}, nil, err
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	n := Note{
		ID:        fmt.Sprintf("n-%d-%s", time.Now().UnixNano(), randomHex(3)),
		Text:      text,
		Images:    cleanImgs,
		CreatedAt: now,
		UpdatedAt: now,
	}
	list = append([]Note{n}, list...)
	if err := s.saveLocked(list); err != nil {
		return Note{}, nil, err
	}
	return n, list, nil
}

// UpdateText modifies an existing note's text content and persists it.
func (s *Store) UpdateText(id, text string) ([]Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.loadLocked()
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
	if err := s.saveLocked(list); err != nil {
		return nil, err
	}
	return list, nil
}

// TogglePin flips the pinned state of a note and persists it.
func (s *Store) TogglePin(id string) ([]Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			list[i].Pinned = !list[i].Pinned
			break
		}
	}
	if err := s.saveLocked(list); err != nil {
		return nil, err
	}
	return list, nil
}

// Delete removes a note and safely deletes any regular image files stored exclusively inside <homeDir>/notes/images/.
func (s *Store) Delete(id string) ([]Note, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.loadLocked()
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
	if err := s.saveLocked(next); err != nil {
		return nil, err
	}

	// Clean up removed local images no longer referenced by any other note (symlink-safe).
	inUse := map[string]bool{}
	for _, n := range next {
		for _, img := range n.Images {
			inUse[pathKey(img)] = true
		}
	}
	for _, img := range removedImgs {
		safe, ok := s.ResolveSafeImagePath(img)
		if !ok {
			continue
		}
		if !inUse[pathKey(safe)] {
			_ = os.Remove(safe)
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
