//go:build !windows

package climesh

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func hideSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 1 && pid != os.Getpid() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	_ = cmd.Process.Kill()
}

// captureProcessStartTime records the OS process start timestamp (via ps lstart)
// so cross-process cancellation can prove the PID was not reused.
func captureProcessStartTime(pid int) string {
	if pid <= 1 {
		return ""
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// verifyAndKillPIDTree refuses pid <= 1 (avoiding kill(-1, SIGKILL)) and verifies BOTH the live
// process command name AND exact OS start timestamp before signaling its process group.
func verifyAndKillPIDTree(pid int, expectedBase, expectedStartTime string) error {
	if pid <= 1 || pid == os.Getpid() {
		return fmt.Errorf("拒绝终止非法或当前进程 PID %d", pid)
	}
	expectedBase = strings.ToLower(strings.TrimSpace(expectedBase))
	expectedStartTime = strings.TrimSpace(expectedStartTime)
	if expectedBase == "" || expectedStartTime == "" {
		return fmt.Errorf("缺少进程名或启动时间校验信息，拒绝跨进程强杀 PID %d", pid)
	}

	actualStart := captureProcessStartTime(pid)
	if actualStart == "" {
		return fmt.Errorf("目标进程 PID %d 已退出或不可访问", pid)
	}
	if actualStart != expectedStartTime {
		return fmt.Errorf("PID %d 启动时间不匹配（疑似 PID 已复用），已取消强杀", pid)
	}

	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return fmt.Errorf("目标进程 PID %d 已退出或不可访问", pid)
	}
	actualBase := strings.ToLower(filepath.Base(strings.TrimSpace(string(out))))
	if actualBase != expectedBase && actualBase != "node" && actualBase != "sh" && actualBase != "bash" {
		return fmt.Errorf("PID %d 当前进程为 %q（预期 %q），疑似 PID 复用，已取消强杀", pid, actualBase, expectedBase)
	}

	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		if err2 := syscall.Kill(pid, syscall.SIGKILL); err2 != nil {
			return fmt.Errorf("终止 PID %d 失败: %w", pid, err2)
		}
	}
	return nil
}
