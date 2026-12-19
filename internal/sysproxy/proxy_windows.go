package sysproxy

import (
	"encoding/json"
	"fmt"
	"net"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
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
func (winBackend) Snapshot() (json.RawMessage, error) {
	opts := []option{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}}
	list := optionList{Count: uint32(len(opts)), Options: &opts[0]}
	list.Size = uint32(unsafe.Sizeof(list))
	size := list.Size
	ok, _, err := queryOption.Call(0, 75, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return nil, fmt.Errorf("读取系统代理: %w", err)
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
	return json.Marshal(winSnapshot{uint32(opts[0].Value), text(opts[1].Value), text(opts[2].Value), text(opts[3].Value)})
}
func apply(s winSnapshot) error {
	server, e := windows.UTF16PtrFromString(s.Server)
	if e != nil {
		return e
	}
	bypass, e := windows.UTF16PtrFromString(s.Bypass)
	if e != nil {
		return e
	}
	auto, e := windows.UTF16PtrFromString(s.AutoURL)
	if e != nil {
		return e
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
	return apply(winSnapshot{Flags: 3, Server: "http=" + addr + ";https=" + addr, Bypass: buildWindowsBypassList(bypassDomains)})
}
func (winBackend) EnablePAC(url string) error {
	return apply(winSnapshot{Flags: 5, AutoURL: url})
}
func (winBackend) Restore(raw json.RawMessage) error {
	var s winSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	return apply(s)
}
