package agent

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func bindTailnetInterface(_, _ string, socket syscall.RawConn) error {
	var bindErr error
	if err := socket.Control(func(fd uintptr) {
		bindErr = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, "tailscale0")
	}); err != nil {
		return err
	}
	return bindErr
}
