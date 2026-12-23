package sysproxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	winFlagDirect       uint32 = 1 // PROXY_TYPE_DIRECT
	winFlagProxy        uint32 = 2 // PROXY_TYPE_PROXY
	winFlagAutoProxyURL uint32 = 4 // PROXY_TYPE_AUTO_PROXY_URL
	winFlagAutoDetect   uint32 = 8 // PROXY_TYPE_AUTO_DETECT

	winInternetSettingsSubkey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
)

var wininet = windows.NewLazySystemDLL("wininet.dll")
var queryOption = wininet.NewProc("InternetQueryOptionW")
var setOption = wininet.NewProc("InternetSetOptionW")
var kernel32 = windows.NewLazySystemDLL("kernel32.dll")
var globalFree = kernel32.NewProc("GlobalFree")
var lstrlenW = kernel32.NewProc("lstrlenW")
var rtlMoveMemory = kernel32.NewProc("RtlMoveMemory")

// Value is uint64 (8 bytes): matches WinINet's union { DWORD; LPWSTR; FILETIME }
// with exact 16-byte layout on 64-bit Windows and 12-byte layout on 32-bit Windows.
type option struct {
	ID    uint32
	Value uint64
}
type optionList struct {
	Size       uint32
	Connection *uint16
	Count      uint32
	Error      uint32
	Options    *option
}
type winSnapshot struct {
	Flags                   uint32
	Server, Bypass, AutoURL string
}
type winBackend struct{}

func platformBackend() Backend { return winBackend{} }

func isMCorePACURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && !strings.EqualFold(host, "localhost") {
		return false
	}
	return strings.EqualFold(u.Path, "/proxy.pac")
}

func matchesMCoreProxyServer(server, appliedGlobal string) bool {
	s := strings.TrimSpace(server)
	g := strings.ToLower(strings.TrimSpace(appliedGlobal))
	if s == "" || g == "" {
		return false
	}
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, val, ok := strings.Cut(part, "="); ok {
			part = strings.TrimSpace(val)
		}
		if strings.ToLower(part) == g {
			return true
		}
	}
	return false
}

func matchesMCorePAC(autoURL, appliedPAC string) bool {
	u := strings.TrimSpace(autoURL)
	if u == "" {
		return false
	}
	if ap := strings.TrimSpace(appliedPAC); ap != "" {
		pu, err1 := url.Parse(u)
		pa, err2 := url.Parse(ap)
		if err1 == nil && err2 == nil {
			// Match exact scheme, host:port, and path (ignoring cache-busting ?v= query).
			return strings.EqualFold(pu.Scheme, pa.Scheme) &&
				strings.EqualFold(pu.Host, pa.Host) &&
				strings.EqualFold(pu.Path, pa.Path)
		}
		return strings.EqualFold(u, ap)
	}
	return isMCorePACURL(u)
}

// normalizeApplySnapshot ensures disabled feature bits never carry stale strings into WinINet.
func normalizeApplySnapshot(s winSnapshot) winSnapshot {
	if s.Flags == 0 {
		s.Flags = winFlagDirect
	}
	if s.Flags&winFlagProxy == 0 || strings.TrimSpace(s.Server) == "" {
		s.Flags &^= winFlagProxy
		s.Server = ""
		s.Bypass = ""
	}
	if s.Flags&winFlagAutoProxyURL == 0 || strings.TrimSpace(s.AutoURL) == "" {
		s.Flags &^= winFlagAutoProxyURL
		s.AutoURL = ""
	}
	if s.Flags == 0 {
		s.Flags = winFlagDirect
	}
	return s
}

// sanitizeSavedSnapshot strips inactive historical registry strings (e.g. leftover ProxyServer or
// AutoConfigURL from previous proxy apps when Flags had them disabled) AND self-polluted MCore PAC URLs
// so backup snapshots never re-write stale or self-referential proxy variables on restore.
func sanitizeSavedSnapshot(s winSnapshot) winSnapshot {
	s = normalizeApplySnapshot(s)
	if isMCorePACURL(s.AutoURL) {
		s.Flags &^= winFlagAutoProxyURL
		s.AutoURL = ""
	}
	if s.Flags == 0 {
		s.Flags = winFlagDirect
	}
	return s
}

func readWinSnapshot() (winSnapshot, error) {
	opts := []option{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}}
	list := optionList{Count: uint32(len(opts)), Options: &opts[0]}
	list.Size = uint32(unsafe.Sizeof(list))
	size := list.Size
	ok, _, err := queryOption.Call(0, 75, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return winSnapshot{}, fmt.Errorf("读取系统代理: %w", err)
	}
	defer func() {
		for _, o := range opts[1:] {
			if o.Value != 0 {
				globalFree.Call(uintptr(o.Value))
			}
		}
	}()
	text := func(v uint64) string {
		if v == 0 {
			return ""
		}
		n, _, _ := lstrlenW.Call(uintptr(v))
		if n == 0 || n > 65535 {
			return ""
		}
		buf := make([]uint16, n)
		rtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(v), n*2)
		return windows.UTF16ToString(buf)
	}
	return winSnapshot{
		Flags:   uint32(opts[0].Value),
		Server:  text(opts[1].Value),
		Bypass:  text(opts[2].Value),
		AutoURL: text(opts[3].Value),
	}, nil
}

func (winBackend) Snapshot() (json.RawMessage, error) {
	snap, err := readWinSnapshot()
	if err != nil {
		return nil, err
	}
	return json.Marshal(sanitizeSavedSnapshot(snap))
}

func cleanupDisabledWindowsRegistryKeys(s winSnapshot) {
	k, err := registry.OpenKey(registry.CURRENT_USER, winInternetSettingsSubkey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	if s.Flags&winFlagAutoProxyURL == 0 {
		_ = k.DeleteValue("AutoConfigURL")
	}
	if s.Flags&winFlagProxy == 0 {
		_ = k.SetDWordValue("ProxyEnable", 0)
		_ = k.DeleteValue("ProxyServer")
		_ = k.DeleteValue("ProxyOverride")
	}
}

func apply(s winSnapshot) error {
	s = normalizeApplySnapshot(s)
	var server, bypass, auto *uint16
	var e error
	if s.Server != "" {
		server, e = windows.UTF16PtrFromString(s.Server)
		if e != nil {
			return e
		}
	}
	if s.Bypass != "" {
		bypass, e = windows.UTF16PtrFromString(s.Bypass)
		if e != nil {
			return e
		}
	}
	if s.AutoURL != "" {
		auto, e = windows.UTF16PtrFromString(s.AutoURL)
		if e != nil {
			return e
		}
	}
	opts := []option{
		{ID: 1, Value: uint64(s.Flags)},
		{ID: 2, Value: uint64(uintptr(unsafe.Pointer(server)))},
		{ID: 3, Value: uint64(uintptr(unsafe.Pointer(bypass)))},
		{ID: 4, Value: uint64(uintptr(unsafe.Pointer(auto)))},
	}
	list := optionList{Count: uint32(len(opts)), Options: &opts[0]}
	list.Size = uint32(unsafe.Sizeof(list))
	ok, _, err := setOption.Call(0, 75, uintptr(unsafe.Pointer(&list)), uintptr(list.Size))
	runtime.KeepAlive(server)
	runtime.KeepAlive(bypass)
	runtime.KeepAlive(auto)
	runtime.KeepAlive(opts)
	if ok == 0 {
		return fmt.Errorf("设置系统代理: %w", err)
	}
	cleanupDisabledWindowsRegistryKeys(s)
	setOption.Call(0, 39, 0, 0)
	setOption.Call(0, 37, 0, 0)
	return nil
}
func sanitizeWindowsBypassEntry(raw string) (entry string, isIP bool, ok bool) {
	d := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(d, "[") && strings.HasSuffix(d, "]") {
		d = d[1 : len(d)-1]
	}
	d = strings.TrimPrefix(d, "*.")
	d = strings.Trim(d, ".")
	if d == "" || len(d) > 253 {
		return "", false, false
	}
	if ip := net.ParseIP(d); ip != nil {
		canon := ip.String()
		if strings.ContainsRune(canon, ':') {
			return "[" + canon + "]", true, true
		}
		return canon, true, true
	}
	if strings.ContainsRune(d, ':') {
		return "", false, false
	}
	for _, lbl := range strings.Split(d, ".") {
		if len(lbl) == 0 || len(lbl) > 63 || lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return "", false, false
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				return "", false, false
			}
		}
	}
	return d, false, true
}

func buildWindowsBypassList(extra []string) string {
	entries := []string{"localhost", "127.*", "[::1]", "<local>"}
	seen := map[string]bool{
		"localhost": true,
		"127.*":     true,
		"[::1]":     true,
		"<local>":   true,
	}
	for _, raw := range extra {
		d, isIP, ok := sanitizeWindowsBypassEntry(raw)
		if !ok {
			continue
		}
		if !seen[d] {
			seen[d] = true
			entries = append(entries, d)
		}
		// Match subdomains in WinINet ProxyOverride too (e.g. example.com -> example.com;*.example.com, corp -> corp;*.corp), skipping IP literals & localhost.
		if !isIP && d != "localhost" {
			sub := "*." + d
			if !seen[sub] {
				seen[sub] = true
				entries = append(entries, sub)
			}
		}
	}
	return strings.Join(entries, ";")
}

func (winBackend) Enable(addr string, bypassDomains []string) error {
	return apply(winSnapshot{Flags: winFlagDirect | winFlagProxy, Server: "http=" + addr + ";https=" + addr, Bypass: buildWindowsBypassList(bypassDomains)})
}
func (winBackend) EnablePAC(url string) error {
	return apply(winSnapshot{Flags: winFlagDirect | winFlagAutoProxyURL, AutoURL: url})
}
func (winBackend) Clear() error {
	return apply(winSnapshot{Flags: winFlagDirect})
}
func (winBackend) Restore(raw json.RawMessage) error {
	var s winSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	return apply(sanitizeSavedSnapshot(s))
}

// computeForeignSafeRestore decides what snapshot to apply on Restore when another proxy app
// (e.g. Clash Verge / v2rayN / FlClash) may have taken over Windows system proxy while MCore ran.
// Returns (nextSnapshot, shouldApply).
func computeForeignSafeRestore(cur, saved winSnapshot, appliedGlobal, appliedPAC string) (winSnapshot, bool) {
	foreignProxy := (cur.Flags&winFlagProxy) != 0 && strings.TrimSpace(cur.Server) != "" && !matchesMCoreProxyServer(cur.Server, appliedGlobal)
	foreignPAC := (cur.Flags&winFlagAutoProxyURL) != 0 && strings.TrimSpace(cur.AutoURL) != "" && !matchesMCorePAC(cur.AutoURL, appliedPAC)

	if foreignProxy || foreignPAC {
		next := cur
		changed := false
		if !foreignPAC && matchesMCorePAC(cur.AutoURL, appliedPAC) {
			next.Flags &^= winFlagAutoProxyURL
			next.AutoURL = ""
			changed = true
		}
		if !foreignProxy && matchesMCoreProxyServer(cur.Server, appliedGlobal) {
			next.Flags &^= winFlagProxy
			next.Server = ""
			next.Bypass = ""
			changed = true
		}
		if !changed {
			return cur, false
		}
		return normalizeApplySnapshot(next), true
	}
	return sanitizeSavedSnapshot(saved), true
}

func (winBackend) RestorePreservingForeign(raw json.RawMessage, appliedGlobal, appliedPAC string) error {
	var saved winSnapshot
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	cur, err := readWinSnapshot()
	if err != nil {
		return apply(sanitizeSavedSnapshot(saved))
	}
	next, shouldApply := computeForeignSafeRestore(cur, saved, appliedGlobal, appliedPAC)
	if !shouldApply {
		return nil
	}
	return apply(next)
}
