//go:build windows

package climesh

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func hideSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 1 && pid != os.Getpid() {
		tk := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
		hideSubprocess(tk)
		_ = tk.Run()
	}
	_ = cmd.Process.Kill()
}

// captureProcessStartTime records the OS kernel process creation timestamp (100ns FILETIME ticks)
// for pid so cross-process cancellation can prove the PID was not reused by another process.
func captureProcessStartTime(pid int) string {
	if pid <= 1 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return ""
	}
	return strconv.FormatInt(creation.Nanoseconds(), 10)
}

// verifyAndKillPIDTree opens pid with query+terminate access, verifies BOTH its live executable image
// AND its exact kernel creation timestamp (preventing PID reuse & TOCTOU races), then terminates it.
func verifyAndKillPIDTree(pid int, expectedBase, expectedStartTime string) error {
	if pid <= 1 || pid == os.Getpid() {
		return fmt.Errorf("拒绝终止非法或当前进程 PID %d", pid)
	}
	expectedBase = strings.ToLower(strings.TrimSpace(expectedBase))
	expectedStartTime = strings.TrimSpace(expectedStartTime)
	if expectedBase == "" || expectedStartTime == "" {
		return fmt.Errorf("缺少进程名或启动时间校验信息，拒绝跨进程强杀 PID %d", pid)
	}

	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("目标进程 PID %d 已退出或不可访问", pid)
	}
	defer windows.CloseHandle(h)

	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return fmt.Errorf("无法校验 PID %d 启动时间: %w", pid, err)
	}
	if strconv.FormatInt(creation.Nanoseconds(), 10) != expectedStartTime {
		return fmt.Errorf("PID %d 启动时间不匹配（疑似 PID 已复用），已取消强杀", pid)
	}

	var buf [windows.MAX_PATH * 2]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return fmt.Errorf("无法校验 PID %d 进程镜像: %w", pid, err)
	}
	actualBase := strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:size])))
	if !matchesExpectedProcess(actualBase, expectedBase) {
		return fmt.Errorf("PID %d 当前进程为 %q（预期 %q），疑似 PID 复用，已取消强杀", pid, actualBase, expectedBase)
	}

	// Terminate the verified handle directly (no PID TOCTOU window), then best-effort reap child tree if still holding the same handle.
	tk := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	hideSubprocess(tk)
	_ = tk.Run()
	if err := windows.TerminateProcess(h, 1); err != nil {
		// If taskkill already terminated the verified handle, check exit code before reporting failure.
		var code uint32
		if gerr := windows.GetExitCodeProcess(h, &code); gerr == nil && code != 259 { // STILL_ACTIVE = 259
			return nil
		}
		return fmt.Errorf("终止 PID %d 失败: %w", pid, err)
	}
	return nil
}

func matchesExpectedProcess(actualBase, expectedBase string) bool {
	if actualBase == expectedBase {
		return true
	}
	ext := filepath.Ext(expectedBase)
	if ext == ".cmd" || ext == ".bat" {
		return actualBase == "cmd.exe" || actualBase == "node.exe"
	}
	if ext == ".ps1" {
		return actualBase == "pwsh.exe" || actualBase == "powershell.exe" || actualBase == "node.exe"
	}
	return strings.TrimSuffix(actualBase, ".exe") == strings.TrimSuffix(expectedBase, ".exe")
}
