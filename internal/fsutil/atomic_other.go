//go:build !windows

package fsutil

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to a temporary file in path's directory, syncs it, sets perm, and atomically renames over path.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".mcore-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// WriteSecretFileAtomic writes secret bytes atomically with strict 0600 permissions.
func WriteSecretFileAtomic(path string, data []byte, perm os.FileMode) error {
	return WriteFileAtomic(path, data, 0o600)
}

// RestrictFileToCurrentUser enforces 0600 owner-only permissions on POSIX systems.
func RestrictFileToCurrentUser(path string) error {
	return os.Chmod(path, 0o600)
}
