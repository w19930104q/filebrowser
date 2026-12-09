package recycle

import (
	"errors"
	"time"
)

// DirName is the hidden top-level directory that contains every user's
// independent recycle bin. It lives under the configured server root so that
// deletes usually stay on the same filesystem and can be served by rename(2).
const DirName = ".filebrowser-recycle"

// DefaultRetentionDays is used when administrator configuration is missing or
// zero.
const DefaultRetentionDays = 30

// Config contains administrator-controlled recycle bin policy.
type Config struct {
	// RetentionDays is how long an item remains in the bin before cleanup.
	// A zero value falls back to DefaultRetentionDays.
	RetentionDays int

	// QuotaBytes is the total capacity shared by all users. Zero means
	// unlimited.
	QuotaBytes int64
}

// Item is the persisted metadata for one deleted file or directory tree.
type Item struct {
	ID           string    `json:"id" storm:"id"`
	UserID       uint      `json:"userID" storm:"index"`
	Username     string    `json:"username"`
	OriginalPath string    `json:"originalPath" storm:"index"`
	OriginalName string    `json:"originalName"`
	ObjectRel    string    `json:"objectRel"`
	IsDir        bool      `json:"isDir"`
	Size         int64     `json:"size"`
	DeletedAt    time.Time `json:"deletedAt" storm:"index"`
	ExpiresAt    time.Time `json:"expiresAt" storm:"index"`
}

// ErrQuotaExceeded is returned when accepting another deletion would exceed
// the administrator-configured total recycle capacity.
var ErrQuotaExceeded = errors.New("recycle bin quota exceeded")

// ErrRestoreConflict indicates that the original location already contains a
// file or directory. Restore must never replace it.
var ErrRestoreConflict = errors.New("original restore location already exists")

// ErrItemNotFound is returned when a recycle item has already been removed.
var ErrItemNotFound = errors.New("recycle item not found")

// QuotaError describes a rejected quota reservation.
type QuotaError struct {
	LimitBytes  int64
	UsedBytes   int64
	NeededBytes int64
}

func (e *QuotaError) Error() string {
	return "recycle bin quota exceeded: limit=" + formatBytes(e.LimitBytes) +
		", used=" + formatBytes(e.UsedBytes) +
		", requested=" + formatBytes(e.NeededBytes)
}

func (e *QuotaError) Unwrap() error { return ErrQuotaExceeded }

// RestoreConflictError carries the conflicting original path for callers and
// HTTP responses.
type RestoreConflictError struct {
	Path string
}

func (e *RestoreConflictError) Error() string {
	return "cannot restore " + e.Path +
		": a file or directory already exists at the original location"
}

func (e *RestoreConflictError) Unwrap() error { return ErrRestoreConflict }

func (c Config) Retention() time.Duration {
	days := c.RetentionDays
	if days == 0 || days < 0 {
		days = DefaultRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return itoa(n) + " B"
	}
	value := float64(n)
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	unitIndex := 0
	for value >= unit && unitIndex < len(units)-1 {
		value /= unit
		unitIndex++
	}
	return formatFloat(value) + " " + units[unitIndex]
}

func formatFloat(v float64) string {
	if v == float64(int64(v)) {
		return itoa(int64(v))
	}
	scaled := int64(v*100 + 0.5)
	return itoa(scaled/100) + "." + pad2(scaled%100)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	negative := v < 0
	if negative {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if negative {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func pad2(v int64) string {
	if v < 10 {
		return "0" + itoa(v)
	}
	return itoa(v)
}
