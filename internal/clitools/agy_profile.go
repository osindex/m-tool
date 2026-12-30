package clitools

import (
	"context"
	"os"
	"path/filepath"
)

// ToolAgy2 is the default second Antigravity account slot (kept as a constant for backward compatibility;
// MCore now supports arbitrary numbered slots agy2..N, claude2..N, codex2..N via accounts.go).
const ToolAgy2 ToolID = "agy2"

// IsAgyAccount reports whether id names any Antigravity account (agy, agy2, agy3, ...).
func IsAgyAccount(id ToolID) bool {
	base, _, ok := ParseAccountID(id)
	return ok && base == ToolAgy
}

// OtherAgyAccount returns the fallback Antigravity account for the classic 2-account pair (agy <-> agy2).
func OtherAgyAccount(id ToolID) ToolID {
	if id == ToolAgy2 {
		return ToolAgy
	}
	return ToolAgy2
}

// Agy2Home returns the isolated profile home of the second Antigravity account under MCore's data directory.
func Agy2Home(mcoreHome string) string {
	return AccountHome(mcoreHome, ToolAgy2)
}

// Agy2Initialized reports whether the agy2 profile has been set up.
func Agy2Initialized(mcoreHome string) bool {
	return AccountInitialized(mcoreHome, ToolAgy2)
}

// InitAgy2Profile creates the agy2 profile home and seeds it with the primary account's settings,
// MCP servers and global rules. Files the profile already has are never overwritten.
func InitAgy2Profile(mcoreHome, userHome string) (string, error) {
	return InitAccountProfile(mcoreHome, userHome, ToolAgy2)
}

func seedFileIfMissing(src, dst string) error {
	if info, err := os.Stat(dst); err == nil && info.Size() > 0 {
		return nil
	}
	raw, err := os.ReadFile(src)
	if err != nil || len(raw) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(dst, raw, 0o600)
}

// AgyLogin is an alias for AccountLogin kept for backward compatibility.
type AgyLogin = AccountLogin

// AgyLoginStatus asks agy whether the given Antigravity account is signed in.
func AgyLoginStatus(ctx context.Context, id ToolID, mcoreHome, userHome string, extraEnv []string) (AgyLogin, error) {
	return AccountLoginStatus(ctx, id, mcoreHome, userHome, extraEnv)
}
