//go:build !linux

package recycle

import "errors"

var errRenameNoReplaceUnsupported = errors.New("atomic no-replace rename is not supported on this platform")

func renameNoReplace(string, string) error {
	return errRenameNoReplaceUnsupported
}

func noReplaceUnsupported(error) bool {
	return true
}
