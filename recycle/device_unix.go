//go:build !windows

package recycle

import (
	"errors"
	"syscall"
)

func isCrossDeviceRenameError(err error) bool {
	var errno syscall.Errno
	return errors.As(err, &errno) && errno == syscall.EXDEV
}
