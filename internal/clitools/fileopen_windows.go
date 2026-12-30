//go:build windows

package clitools

import "os"

func openRegularFileInRoot(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY, 0)
}
