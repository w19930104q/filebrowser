package recycle

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

// moveTree moves a file or directory tree. When noReplace is true, the final
// destination must not already exist; this is used by restore so a concurrent
// creator can never be overwritten. It first tries a rename, which is
// atomic and O(1) for a top-level directory even when that directory contains
// tens of thousands of entries. If rename crosses a mount point, it performs a
// complete preserving copy and only removes the source after the copy has
// succeeded.
func moveTree(src, dst string, noReplace bool) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}

	var err error
	if noReplace {
		err = renameNoReplace(src, dst)
		if err == nil {
			return nil
		}
		if noReplaceUnsupported(err) {
			err = os.Rename(src, dst)
		}
	} else {
		err = os.Rename(src, dst)
	}
	if err == nil {
		return nil
	}

	var linkErr *os.LinkError
	if !errors.As(err, &linkErr) || !isCrossDeviceRenameError(linkErr.Err) {
		return err
	}

	if copyErr := copyTreePreserving(src, dst); copyErr != nil {
		// Remove a partial destination. The source was never modified.
		_ = os.RemoveAll(dst)
		return copyErr
	}

	if removeErr := os.RemoveAll(src); removeErr != nil {
		// The copy is complete but the original could not be removed. Remove
		// the copied destination so the operation cannot leave two live copies
		// in the recycle state machine; the source remains authoritative.
		_ = os.RemoveAll(dst)
		return removeErr
	}
	return nil
}

// copyTreePreserving copies a tree without following symlinks. Regular file
// contents, sizes, modes, timestamps, directory hierarchy and symlink targets
// are preserved.
func copyTreePreserving(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}

	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.Symlink(target, dst); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return nil

	case info.Mode().IsRegular():
		return copyRegularFilePreserving(src, dst, info)

	case info.IsDir():
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		if err := applyTimes(dst, info); err != nil {
			return err
		}

		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			childSrc := filepath.Join(src, entry.Name())
			childDst := filepath.Join(dst, entry.Name())
			if err := copyTreePreserving(childSrc, childDst); err != nil {
				return err
			}
		}
		if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
			return err
		}
		return applyTimes(dst, info)

	default:
		// FIFOs, sockets and device nodes cannot be copied as data streams.
		// Same-filesystem deletes use rename and preserve them; a cross-mount
		// move reports failure instead of silently dropping the entry.
		return &os.PathError{Op: "copy", Path: src, Err: errors.New("unsupported special file type")}
	}
}

func copyRegularFilePreserving(src, dst string, info os.FileInfo) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}

	buf := make([]byte, 1<<20)
	_, copyErr := io.CopyBuffer(out, in, buf)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}

	if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
		return err
	}
	return applyTimes(dst, info)
}

func applyTimes(path string, info os.FileInfo) error {
	modTime := info.ModTime()
	return os.Chtimes(path, modTime, modTime)
}
