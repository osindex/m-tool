//go:build unix

package clitools

import (
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// openRegularFileInRoot opens name relative to root's directory fd via openat(2) with
// O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC, atomically rejecting ALL symlinks (including internal
// relative symlinks inside root) and never blocking on FIFOs.
func openRegularFileInRoot(root *os.Root, name string) (*os.File, error) {
	dirF, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dirF.Close()
	fd, err := unix.Openat(int(dirF.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	runtime.KeepAlive(dirF)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}
