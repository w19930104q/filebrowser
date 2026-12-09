//go:build windows

package recycle

import "strings"

func isCrossDeviceRenameError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "not same device") || strings.Contains(message, "cross-device")
}
