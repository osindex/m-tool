package proxy

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// ResolveAvailableAddr checks whether preferred (host:port) can be bound.
// If it is already in use or port == 0, it automatically finds the next available
// port on the same host (avoiding any addresses listed in reserved).
func ResolveAvailableAddr(preferred string, reserved map[string]bool) (actual string, fallback bool, err error) {
	preferred = strings.TrimSpace(preferred)
	if preferred == "" {
		return "", false, nil
	}
	host, portStr, err := net.SplitHostPort(preferred)
	if err != nil {
		return "", false, fmt.Errorf("监听地址格式无效 (%q): %w", preferred, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", false, fmt.Errorf("端口无效 (%q)", preferred)
	}

	tryAddr := func(candidate string) (string, bool) {
		if reserved != nil && reserved[candidate] {
			return "", false
		}
		ln, lerr := net.Listen("tcp", candidate)
		if lerr != nil {
			return "", false
		}
		bound := ln.Addr().String()
		_ = ln.Close()
		if reserved != nil && reserved[bound] {
			return "", false
		}
		return bound, true
	}

	// 1. Try the preferred port first (if non-zero).
	if port > 0 {
		if bound, ok := tryAddr(net.JoinHostPort(host, strconv.Itoa(port))); ok {
			if reserved != nil {
				reserved[bound] = true
			}
			return bound, false, nil
		}
		// 2. Scan nearby ports (+1 .. +60) for a clean predictable fallback.
		for offset := 1; offset <= 60; offset++ {
			candPort := port + offset
			if candPort > 65535 {
				break
			}
			if bound, ok := tryAddr(net.JoinHostPort(host, strconv.Itoa(candPort))); ok {
				if reserved != nil {
					reserved[bound] = true
				}
				return bound, true, nil
			}
		}
	}

	// 3. Fall back to OS-assigned ephemeral port on the same host.
	if bound, ok := tryAddr(net.JoinHostPort(host, "0")); ok {
		if reserved != nil {
			reserved[bound] = true
		}
		return bound, port != 0, nil
	}
	return "", false, fmt.Errorf("无法在 %s 上找到可用端口", host)
}

// PickFreePorts returns three distinct available loopback addresses for SOCKS5, HTTP, and PAC.
func PickFreePorts(preferredSOCKS, preferredHTTP, preferredPAC string) (socks, httpAddr, pac string, err error) {
	if strings.TrimSpace(preferredSOCKS) == "" {
		preferredSOCKS = "127.0.0.1:10808"
	}
	if strings.TrimSpace(preferredHTTP) == "" {
		preferredHTTP = "127.0.0.1:10809"
	}
	if strings.TrimSpace(preferredPAC) == "" {
		preferredPAC = "127.0.0.1:10810"
	}
	reserved := map[string]bool{}
	socks, _, err = ResolveAvailableAddr(preferredSOCKS, reserved)
	if err != nil {
		return "", "", "", err
	}
	httpAddr, _, err = ResolveAvailableAddr(preferredHTTP, reserved)
	if err != nil {
		return "", "", "", err
	}
	pac, _, err = ResolveAvailableAddr(preferredPAC, reserved)
	if err != nil {
		return "", "", "", err
	}
	return socks, httpAddr, pac, nil
}
