package proxy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Entry represents a selectable upstream proxy node loaded either from a standard open-protocol
// file (ss://, socks5://, http://, JSON, Clash YAML) or via an installed external proxy plugin.
type Entry struct {
	ID         string `json:"id"`
	SourceName string `json:"source_name"`
	SourcePath string `json:"source_path"`
	SourceKind string `json:"source_kind"` // "uri" | "json" | "yaml" | "plugin:<id>"
	PluginID   string `json:"plugin_id,omitempty"`
	PluginName string `json:"plugin_name,omitempty"`
	Node       Node   `json:"-"`
}

// DisplayTitle returns a clean label for UI lists without exposing credentials.
func (e Entry) DisplayTitle() string {
	return e.Node.Name
}

// DisplaySubtitle returns source, protocol, ISP, address and cipher summary (never exposing passwords).
func (e Entry) DisplaySubtitle() string {
	parts := []string{}
	if e.SourceName != "" {
		parts = append(parts, e.SourceName)
	}
	if e.PluginName != "" {
		parts = append(parts, "插件:"+e.PluginName)
	} else if proto := e.Node.ProtocolBadge(); proto != "" {
		parts = append(parts, proto)
	}
	if e.Node.ISP != "" {
		parts = append(parts, e.Node.ISP)
	}
	parts = append(parts, e.Node.Addr())
	if e.Node.Method != "" {
		parts = append(parts, e.Node.Method)
	}
	return strings.Join(parts, " · ")
}

// SourceSummary summarizes one discovered or imported proxy source file.
type SourceSummary struct {
	Name       string
	Path       string
	Kind       string
	PluginName string
	Count      int
}

// Catalog holds all loaded proxy entries, source files, and discovered external plugins.
type Catalog struct {
	Sources []SourceSummary
	Entries []Entry
	Plugins []Plugin
}

// ProxiesStoreDir returns <homeDir>/proxies where dropped proxy files are persisted.
func ProxiesStoreDir(homeDir string) string {
	return filepath.Join(homeDir, "proxies")
}

// DiscoverDefaultDirs finds existing proxies/ (and legacy nodes/) directories near home, workspace, cwd, or exe.
func DiscoverDefaultDirs(homeDir, workspaceDir string) []string {
	candidates := []string{ProxiesStoreDir(homeDir)}
	dirNames := []string{"proxies", "nodes"}

	addBase := func(base string) {
		if strings.TrimSpace(base) == "" {
			return
		}
		for _, sub := range dirNames {
			candidates = append(candidates, filepath.Join(base, sub))
		}
	}

	if workspaceDir != "" {
		addBase(workspaceDir)
		addBase(filepath.Dir(workspaceDir))
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		addBase(cwd)
		addBase(filepath.Dir(cwd))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		dir := filepath.Dir(exe)
		for i := 0; i < 4; i++ {
			addBase(dir)
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}

	seen := map[string]bool{}
	var out []string
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		key := strings.ToLower(filepath.Clean(abs))
		if seen[key] {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			continue
		}
		seen[key] = true
		out = append(out, abs)
	}
	return out
}

// IsSupportedProxyFile reports whether a file path has an extension handled natively or by an installed plugin.
func IsSupportedProxyFile(path string, plugins ...Plugin) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	switch ext {
	case ".txt", ".uri", ".list", ".sub", ".conf", ".json", ".yaml", ".yml":
		return true
	}
	for _, p := range plugins {
		if len(p.Manifest.Extensions) > 0 && slices.Contains(p.Manifest.Extensions, ext) {
			return true
		}
	}
	return false
}

// LoadFromFile loads proxy entries from a file using MCore's built-in standard protocol parsers first,
// falling back to installed external plugins when present.
func LoadFromFile(path string, plugins ...Plugin) ([]Entry, Entry, error) {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return nil, Entry{}, err
	}
	ext := strings.ToLower(filepath.Ext(abs))
	baseName := strings.TrimSuffix(filepath.Base(abs), filepath.Ext(abs))

	// 1. Try built-in standard open protocols (ss://, socks5://, http://, https://, standard JSON, Clash YAML).
	stdNodes, kind, stdErr := LoadStandardFile(abs)
	if stdErr == nil && len(stdNodes) > 0 {
		entries := make([]Entry, 0, len(stdNodes))
		for _, n := range stdNodes {
			if n.Region == "" {
				n.Region = baseName
			}
			entries = append(entries, Entry{
				ID:         makeEntryID(abs, n.Name),
				SourceName: baseName,
				SourcePath: abs,
				SourceKind: kind,
				Node:       n,
			})
		}
		return entries, entries[0], nil
	}

	// 2. Delegate to any installed external proxy plugin that supports this file extension.
	var pluginErr error
	for _, p := range plugins {
		if !p.MatchesExtension(ext) {
			continue
		}
		nodes, preferredName, pKind, perr := p.ParseFile(context.Background(), abs)
		if perr != nil {
			if pluginErr == nil {
				pluginErr = perr
			}
			continue
		}
		if len(nodes) == 0 {
			continue
		}
		entries := make([]Entry, 0, len(nodes))
		var preferred Entry
		for _, n := range nodes {
			if n.Region == "" {
				n.Region = baseName
			}
			ent := Entry{
				ID:         makeEntryID(abs, n.Name),
				SourceName: baseName,
				SourcePath: abs,
				SourceKind: pKind,
				PluginID:   p.Manifest.ID,
				PluginName: p.Manifest.Name,
				Node:       n,
			}
			entries = append(entries, ent)
			if preferredName != "" && n.Name == preferredName && preferred.ID == "" {
				preferred = ent
			}
		}
		if preferred.ID == "" {
			preferred = entries[0]
		}
		return entries, preferred, nil
	}

	if pluginErr != nil {
		return nil, Entry{}, pluginErr
	}
	if stdErr != nil {
		if len(plugins) == 0 {
			return nil, Entry{}, fmt.Errorf("解析 %s 失败（内置支持 ss://、socks5://、http://、标准 JSON/YAML；自定义协议请安装对应插件）: %w", filepath.Base(abs), stdErr)
		}
		return nil, Entry{}, fmt.Errorf("解析 %s 失败: %w", filepath.Base(abs), stdErr)
	}
	return nil, Entry{}, fmt.Errorf("%s 中没有可用代理节点", filepath.Base(abs))
}

// LoadCatalog scans watched directories, imported files, and installed external plugins.
func LoadCatalog(homeDir, workspaceDir string, extraDirs, importedFiles []string) Catalog {
	plugins := DiscoverPlugins(homeDir)
	dirs := DiscoverDefaultDirs(homeDir, workspaceDir)

	seenDir := map[string]bool{}
	for _, d := range dirs {
		seenDir[strings.ToLower(filepath.Clean(d))] = true
	}
	for _, d := range extraDirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		key := strings.ToLower(filepath.Clean(abs))
		if seenDir[key] {
			continue
		}
		if info, err := os.Stat(abs); err == nil && info.IsDir() {
			seenDir[key] = true
			dirs = append(dirs, abs)
		}
	}

	seenFile := map[string]bool{}
	var files []string
	addFile := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		key := strings.ToLower(filepath.Clean(abs))
		if seenFile[key] || !IsSupportedProxyFile(abs, plugins...) {
			return
		}
		if info, err := os.Stat(abs); err != nil || info.IsDir() {
			return
		}
		seenFile[key] = true
		files = append(files, abs)
	}

	for _, f := range importedFiles {
		addFile(f)
	}
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, de := range ents {
			if de.IsDir() {
				continue
			}
			addFile(filepath.Join(d, de.Name()))
		}
	}

	sort.Slice(files, func(i, j int) bool {
		return strings.ToLower(filepath.Base(files[i])) < strings.ToLower(filepath.Base(files[j]))
	})

	cat := Catalog{Plugins: plugins}
	seenID := map[string]bool{}
	for _, f := range files {
		entries, _, err := LoadFromFile(f, plugins...)
		if err != nil || len(entries) == 0 {
			continue
		}
		added := 0
		for _, e := range entries {
			if seenID[e.ID] {
				continue
			}
			seenID[e.ID] = true
			cat.Entries = append(cat.Entries, e)
			added++
		}
		if added > 0 {
			cat.Sources = append(cat.Sources, SourceSummary{
				Name:       entries[0].SourceName,
				Path:       f,
				Kind:       entries[0].SourceKind,
				PluginName: entries[0].PluginName,
				Count:      added,
			})
		}
	}
	return cat
}

// ImportResult describes the result of dragging/dropping or importing files/folders.
type ImportResult struct {
	ImportedFiles []string
	Entries       []Entry
	Preferred     *Entry
	Skipped       []string
}

// ImportPaths validates and persists dropped/selected files or folders.
// Standard list files (.txt/.uri/.list/.yaml/.yml/.tsv) outside <homeDir>/proxies are copied
// into <homeDir>/proxies so they remain available across restarts; .json files stay referenced
// in-place to preserve relative references.
func ImportPaths(homeDir string, paths []string) (ImportResult, error) {
	var res ImportResult
	storeDir := ProxiesStoreDir(homeDir)
	plugins := DiscoverPlugins(homeDir)

	var candidateFiles []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			res.Skipped = append(res.Skipped, filepath.Base(p))
			continue
		}
		if info.IsDir() {
			ents, rerr := os.ReadDir(p)
			if rerr != nil {
				res.Skipped = append(res.Skipped, filepath.Base(p))
				continue
			}
			for _, de := range ents {
				if !de.IsDir() && IsSupportedProxyFile(de.Name(), plugins...) {
					candidateFiles = append(candidateFiles, filepath.Join(p, de.Name()))
				}
			}
			continue
		}
		candidateFiles = append(candidateFiles, p)
	}

	if len(candidateFiles) == 0 {
		return res, fmt.Errorf("未找到支持的代理文件（支持 ss://、socks5://、http://、标准 JSON/YAML 或已安装插件格式）")
	}

	var firstErr error
	for _, src := range candidateFiles {
		abs, err := filepath.Abs(src)
		if err != nil {
			res.Skipped = append(res.Skipped, filepath.Base(src))
			continue
		}
		entries, pref, err := LoadFromFile(abs, plugins...)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			res.Skipped = append(res.Skipped, filepath.Base(src))
			continue
		}

		finalPath := abs
		ext := strings.ToLower(filepath.Ext(abs))
		if ext != ".json" {
			if rel, rerr := filepath.Rel(storeDir, abs); rerr != nil || strings.HasPrefix(rel, "..") {
				if mkerr := os.MkdirAll(storeDir, 0o700); mkerr == nil {
					dst := filepath.Join(storeDir, filepath.Base(abs))
					if data, rferr := os.ReadFile(abs); rferr == nil {
						if werr := os.WriteFile(dst, data, 0o600); werr == nil {
							if copiedEntries, copiedPref, lerr := LoadFromFile(dst, plugins...); lerr == nil {
								finalPath = dst
								entries = copiedEntries
								pref = copiedPref
							}
						}
					}
				}
			}
		}

		res.ImportedFiles = append(res.ImportedFiles, finalPath)
		res.Entries = append(res.Entries, entries...)
		if res.Preferred == nil {
			p := pref
			res.Preferred = &p
		}
	}

	if len(res.Entries) == 0 {
		if firstErr != nil {
			return res, firstErr
		}
		return res, fmt.Errorf("拖入的文件中没有可用的代理节点")
	}
	return res, nil
}

func makeEntryID(absPath, nodeName string) string {
	return strings.ToLower(filepath.Clean(absPath)) + "::" + nodeName
}

func normalizeSourceKey(path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return strings.ToLower(filepath.Clean(p))
}

// FilterCatalog removes any entries/sources hidden by the user and recomputes source counts.
func FilterCatalog(cat Catalog, hiddenSources, hiddenNodeIDs []string) Catalog {
	if len(hiddenSources) == 0 && len(hiddenNodeIDs) == 0 {
		return cat
	}
	hidSrc := make(map[string]bool, len(hiddenSources))
	for _, s := range hiddenSources {
		if k := normalizeSourceKey(s); k != "" {
			hidSrc[k] = true
		}
	}
	hidID := make(map[string]bool, len(hiddenNodeIDs))
	for _, id := range hiddenNodeIDs {
		if k := strings.TrimSpace(id); k != "" {
			hidID[k] = true
		}
	}

	out := Catalog{Plugins: cat.Plugins}
	counts := make(map[string]int, len(cat.Sources))
	for _, e := range cat.Entries {
		srcKey := normalizeSourceKey(e.SourcePath)
		if hidSrc[srcKey] || hidID[e.ID] {
			continue
		}
		out.Entries = append(out.Entries, e)
		counts[srcKey]++
	}
	for _, src := range cat.Sources {
		srcKey := normalizeSourceKey(src.Path)
		if hidSrc[srcKey] {
			continue
		}
		if n := counts[srcKey]; n > 0 {
			cp := src
			cp.Count = n
			out.Sources = append(out.Sources, cp)
		}
	}
	return out
}

// IsStoredProxyFile reports whether path is a file strictly inside <homeDir>/proxies.
func IsStoredProxyFile(homeDir, path string) bool {
	if strings.TrimSpace(homeDir) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	storeDir, err := filepath.Abs(ProxiesStoreDir(homeDir))
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(storeDir, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// RemoveStoredProxyFile deletes a regular, non-symlink proxy copy strictly inside <homeDir>/proxies.
// Both the leaf file and its resolved parent directory must reside within the real <homeDir>/proxies tree;
// files outside <homeDir>/proxies (including symlinked parents) are never deleted from disk.
func RemoveStoredProxyFile(homeDir, path string) (bool, error) {
	if !IsStoredProxyFile(homeDir, path) {
		return false, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return false, nil
	}
	realStore, err := filepath.EvalSymlinks(ProxiesStoreDir(homeDir))
	if err != nil {
		return false, nil
	}
	realParent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return false, nil
	}
	rel, err := filepath.Rel(realStore, realParent)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false, nil
	}
	if err := os.Remove(abs); err != nil {
		return false, err
	}
	return true, nil
}
