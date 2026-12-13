//go:build !linux

package agent

import "syscall"

func bindTailnetInterface(_, _ string, _ syscall.RawConn) error {
	return ErrTailscaleUnavailable
}
