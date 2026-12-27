//go:build !darwin

package dhcp

import "syscall"

func bindSocketToInterface(fd uintptr, _ string) error {
	_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	return nil
}
