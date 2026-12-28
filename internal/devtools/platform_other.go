//go:build !windows

package devtools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func hideWindow(cmd *exec.Cmd) {}

// LivePathDirs returns live OS PATH additions on platforms with a separate system PATH store.
func LivePathDirs() []string { return livePathDirs() }

func livePathDirs() []string { return nil }

func quotePOSIXSinglePath(dir string) string {
	return "'" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
}

// AddDirToUserPATH appends dir to ~/.zprofile (macOS) or ~/.bashrc (Linux).
func AddDirToUserPATH(dir string) error {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" || dir == "." {
		return fmt.Errorf("无效目录")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	profile := filepath.Join(home, ".bashrc")
	if runtime.GOOS == "darwin" {
		profile = filepath.Join(home, ".zprofile")
	}
	raw, _ := os.ReadFile(profile)
	line := fmt.Sprintf(`export PATH=%s:"$PATH"`, quotePOSIXSinglePath(dir))
	if strings.Contains(string(raw), dir) {
		return nil
	}
	next := strings.TrimRight(string(raw), "\n")
	if next != "" {
		next += "\n"
	}
	next += line + "\n"
	return os.WriteFile(profile, []byte(next), 0o644)
}
