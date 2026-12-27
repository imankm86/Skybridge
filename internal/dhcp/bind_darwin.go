//go:build darwin

package dhcp

import (
	"net"
	"syscall"
)

const darwinIPBoundIF = 25 // IP_BOUND_IF from <netinet/in.h> on macOS

func bindSocketToInterface(fd uintptr, ifaceName string) error {
	_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEPORT, 1)
	_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	if ifaceName == "" {
		return nil
	}
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return err
	}
	return syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, darwinIPBoundIF, iface.Index)
}
