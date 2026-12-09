package fbhttp

import (
	"os"
	"path"
	"path/filepath"

	"github.com/spf13/afero"
)

// quotaSourceSize returns the payload size CopyFile will stream. For a normal
// file this is its Lstat/Stat size; for an in-scope symlink it follows the
// link because fileutils.CopyFile opens the source and copies its contents.
func quotaSourceSize(fsys afero.Fs, name string) int64 {
	info, err := fsys.Stat(name)
	if err == nil && info.Mode().IsRegular() {
		return info.Size()
	}
	return regularFileSize(fsys, name)
}

func cleanQuotaPath(name string) string {
	return path.Clean("/" + filepath.ToSlash(name))
}

// copyQuotaDelta estimates the final account footprint change of
// fileutils.Copy. Copy preserves the source and writes each source file to
// the matching destination relative path. When override replaces an existing
// destination file, its old size is subtracted so the cap uses the new size
// rather than adding both versions.
func copyQuotaDelta(fsys afero.Fs, src, dst string) (int64, error) {
	src = cleanQuotaPath(src)
	dst = cleanQuotaPath(dst)

	srcInfo, err := fsys.Stat(src)
	if err != nil {
		return 0, err
	}

	if !srcInfo.IsDir() {
		return quotaSourceSize(fsys, src) - regularFileSize(fsys, dst), nil
	}

	var delta int64
	err = afero.Walk(fsys, src, func(walkPath string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		walkPath = filepath.ToSlash(walkPath)
		if walkPath == src || info.IsDir() {
			return nil
		}

		rel, relErr := filepath.Rel(src, walkPath)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		destinationPath := path.Join(dst, rel)
		delta += quotaSourceSize(fsys, walkPath) - regularFileSize(fsys, destinationPath)
		return nil
	})
	if err != nil {
		return 0, err
	}

	return delta, nil
}

// moveQuotaDelta estimates the footprint change of a rename/move. A rename
// inside the same account moves existing bytes and does not add the source
// size. Only destination files replaced by the move disappear from the old
// location accounting, so the delta is the negative size of matched existing
// destination files. The cross-device fallback copies first and removes the
// source afterward, yielding the same final footprint.
func moveQuotaDelta(fsys afero.Fs, src, dst string) (int64, error) {
	src = cleanQuotaPath(src)
	dst = cleanQuotaPath(dst)

	srcInfo, err := fsys.Stat(src)
	if err != nil {
		return 0, err
	}

	if !srcInfo.IsDir() {
		return -lstatRegularEntrySize(fsys, dst), nil
	}

	var replaced int64
	err = afero.Walk(fsys, src, func(walkPath string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		walkPath = filepath.ToSlash(walkPath)
		if walkPath == src || info.IsDir() {
			return nil
		}

		rel, relErr := filepath.Rel(src, walkPath)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		destinationPath := path.Join(dst, rel)
		replaced += lstatRegularEntrySize(fsys, destinationPath)
		return nil
	})
	if err != nil {
		return 0, err
	}

	return -replaced, nil
}

// withAccountQuotaLock serializes quota-sensitive filesystem mutations for
// one user. The lock is held across planning and the actual recursive copy or
// move so concurrent uploads cannot interleave their capacity decisions.
func withAccountQuotaLock(d *data, fn func() error) error {
	mu := d.quota.UserLock(d.user.ID)
	mu.Lock()
	defer mu.Unlock()
	return fn()
}
