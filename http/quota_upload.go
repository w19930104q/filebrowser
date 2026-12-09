package fbhttp

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path"

	fberrors "github.com/filebrowser/filebrowser/v2/errors"
	"github.com/filebrowser/filebrowser/v2/quota"
	"github.com/spf13/afero"
)

// fsRealPath returns the backing filesystem path when the filesystem exposes
// RealPath. TUS cache keys use it so the in-memory and Redis entries match
// the path produced by FileInfo.RealPath.
func fsRealPath(fsys afero.Fs, name string) string {
	if realPathFS, ok := fsys.(interface{ RealPath(string) (string, error) }); ok {
		if realPath, err := realPathFS.RealPath(name); err == nil {
			return realPath
		}
	}
	return name
}

// regularFileSize returns the size of an existing regular destination. It uses
// Lstat first so a symlink's own mode is not mistaken for a regular file.
// Following the link is only a fallback for filesystems without Lstat.
func regularFileSize(fsys afero.Fs, name string) int64 {
	if lister, ok := fsys.(afero.Lstater); ok {
		info, _, err := lister.LstatIfPossible(name)
		if err == nil && info.Mode().IsRegular() {
			return info.Size()
		}
	}

	info, err := fsys.Stat(name)
	if err == nil && info.Mode().IsRegular() {
		return info.Size()
	}
	return 0
}

// lstatRegularEntrySize returns the size of the directory entry itself only
// when it is a regular file. Atomic rename replaces a symlink entry without
// removing its target, so subtracting the followed target size would misstate
// the final account usage.
func lstatRegularEntrySize(fsys afero.Fs, name string) int64 {
	if lister, ok := fsys.(afero.Lstater); ok {
		info, _, err := lister.LstatIfPossible(name)
		if err == nil && info.Mode().IsRegular() {
			return info.Size()
		}
		return 0
	}

	info, err := fsys.Stat(name)
	if err == nil && info.Mode().IsRegular() {
		return info.Size()
	}
	return 0
}

type quotaCountingWriter struct {
	file    afero.File
	limit   *int64
	base    int64
	written int64
}

func (w *quotaCountingWriter) Write(p []byte) (int, error) {
	if w.limit != nil {
		if err := quota.CheckIncrementalLimit(w.limit, w.base, w.written, int64(len(p))); err != nil {
			return 0, err
		}
	}

	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func newUploadTempName(dst string) string {
	var randomBytes [8]byte
	if _, err := rand.Read(randomBytes[:]); err != nil {
		// crypto/rand should never fail in a supported runtime. Falling back to
		// a fixed suffix still leaves O_EXCL and the process-unique timestamp
		// callers can add if needed.
		return path.Join(path.Dir(dst), "."+path.Base(dst)+".upload.part")
	}

	return path.Join(
		path.Dir(dst),
		"."+path.Base(dst)+".upload-"+hex.EncodeToString(randomBytes[:])+".part",
	)
}

// writeUploadAtomically streams an upload to a temporary file in the same
// directory and renames it over the destination only after the complete
// payload has been synced. The per-user quota lock covers the check, transfer
// and commit, making concurrent account uploads decide against one another.
func writeUploadAtomically(
	d *data,
	dst string,
	in io.Reader,
	contentLength int64,
	fileMode fs.FileMode,
	dirMode fs.FileMode,
) (os.FileInfo, error) {
	manager := d.quota
	userLock := manager.UserLock(d.user.ID)
	userLock.Lock()
	defer userLock.Unlock()

	oldSize := lstatRegularEntrySize(d.user.Fs, dst)
	knownLength := contentLength >= 0

	var incrementalBase int64
	if knownLength {
		// Final footprint = current usage - old destination + new payload.
		// Equality is allowed because CheckDeltaLocked rejects only "> limit".
		delta := contentLength - oldSize
		if err := manager.CheckDeltaLocked(d.user.StorageLimit, d.user.Fs, d.user.ID, delta); err != nil {
			return nil, err
		}
	} else {
		usedBefore, err := quota.Usage(d.user.Fs)
		if err != nil {
			return nil, err
		}
		// The lock is held, so active TUS offsets cannot change while this
		// stream runs. Include their pending tails in the conservative base.
		incrementalBase = usedBefore + manager.PendingLocked(d.user.ID)
	}

	dir := path.Dir(dst)
	if err := d.user.Fs.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}

	tmpName := newUploadTempName(dst)
	tmpFile, err := d.user.Fs.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return nil, err
	}

	cleanupTemp := func() {
		_ = d.user.Fs.Remove(tmpName)
	}

	var written int64
	if knownLength {
		// Read one byte past the declared length to detect a body that does
		// not match Content-Length. Quota admission used the declared exact size.
		written, err = io.Copy(tmpFile, io.LimitReader(in, contentLength+1))
		if err != nil {
			_ = tmpFile.Close()
			cleanupTemp()
			return nil, err
		}
		if written > contentLength {
			_ = tmpFile.Close()
			cleanupTemp()
			return nil, fberrors.ErrInvalidRequestParams
		}
		if written < contentLength {
			_ = tmpFile.Close()
			cleanupTemp()
			return nil, io.ErrUnexpectedEOF
		}
	} else {
		writer := &quotaCountingWriter{
			file:  tmpFile,
			limit: d.user.StorageLimit,
			base:  incrementalBase,
		}
		written, err = io.Copy(writer, in)
		if err != nil {
			_ = tmpFile.Close()
			cleanupTemp()
			return nil, err
		}
	}

	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanupTemp()
		return nil, err
	}
	if err := tmpFile.Close(); err != nil {
		cleanupTemp()
		return nil, err
	}

	if err := d.user.Fs.Rename(tmpName, dst); err != nil {
		cleanupTemp()
		return nil, err
	}

	info, err := d.user.Fs.Stat(dst)
	if err != nil {
		return nil, err
	}

	_ = written
	return info, nil
}
