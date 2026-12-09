package quota

import (
	"fmt"
	"os"
	"sync"

	fberrors "github.com/filebrowser/filebrowser/v2/errors"
	"github.com/spf13/afero"
)

// Session tracks the declared size and acknowledged offset of one resumable
// upload. The upload's partial file is also visible in the filesystem scan;
// PendingBytes prevents its unwritten tail from being forgotten.
type Session struct {
	Key    string
	Length int64
	Offset int64
}

// Manager keeps per-account quota decisions serialized. A single mutex per
// user is enough because all quota-sensitive operations in one process run
// against the same scoped home directory. The lock is intentionally held for
// complete ordinary uploads and recursive copies so two concurrent decisions
// cannot both reserve the same remaining bytes.
type Manager struct {
	locks    sync.Map // uint -> *sync.Mutex
	sessions map[uint]map[string]*Session
}

// NewManager creates a quota manager.
func NewManager() *Manager {
	return &Manager{sessions: make(map[uint]map[string]*Session)}
}

var defaultManager = NewManager()

// Default returns the process-wide manager used by handlers that are wired
// with a storage value created outside bolt.NewStorage (mainly tests).
func Default() *Manager {
	return defaultManager
}

// UserLock returns the mutex that serializes quota decisions for one account.
// Callers that need a check-and-write critical section must lock it and keep
// it locked for the whole operation.
func (m *Manager) UserLock(userID uint) *sync.Mutex {
	value, _ := m.locks.LoadOrStore(userID, &sync.Mutex{})
	return value.(*sync.Mutex)
}

// Usage sums the apparent sizes of regular files in the user's scoped
// filesystem. Directories, symlinks, devices and other non-regular entries
// contribute zero. Afero walks entries with Lstat information, so an
// escaping symlink is not counted as the target's bytes.
func Usage(fsys afero.Fs) (int64, error) {
	var used int64

	err := afero.Walk(fsys, "/", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			used += info.Size()
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	return used, nil
}

// Usage is the manager method form of Usage for callers that already hold a
// manager from the request context.
func (m *Manager) Usage(fsys afero.Fs) (int64, error) {
	return Usage(fsys)
}

// ExceededError builds the explicit quota error reported to the client.
func ExceededError(used, pending, delta, limit int64) error {
	projected := used + pending + delta
	return fmt.Errorf("%w: projected %d bytes, limit %d bytes",
		fberrors.ErrStorageQuotaExceeded, projected, limit)
}

// CheckDeltaLocked checks the final footprint change delta against the limit.
// The caller must hold the mutex returned by UserLock. A nil limit means
// the account has no cap.
func (m *Manager) CheckDeltaLocked(limit *int64, fsys afero.Fs, userID uint, delta int64) error {
	if limit == nil {
		return nil
	}

	used, err := Usage(fsys)
	if err != nil {
		return err
	}

	pending := m.PendingLocked(userID)
	if used+pending+delta > *limit {
		return ExceededError(used, pending, delta, *limit)
	}

	return nil
}

// PendingLocked returns the number of bytes still expected by active resumable
// uploads for the account. The caller must hold the account lock.
func (m *Manager) PendingLocked(userID uint) int64 {
	var pending int64
	for _, session := range m.sessions[userID] {
		if session.Length > session.Offset {
			pending += session.Length - session.Offset
		}
	}
	return pending
}

// BeginTus reserves a resumable upload's declared final size. oldSize is the
// size of a regular destination that the new upload will replace. The check
// uses the replacement delta so overwriting an equal-sized file does not add
// its old bytes twice.
func (m *Manager) BeginTus(
	userID uint,
	limit *int64,
	fsys afero.Fs,
	key string,
	length int64,
	oldSize int64,
) (*Session, error) {
	mu := m.UserLock(userID)
	mu.Lock()
	defer mu.Unlock()

	used, err := Usage(fsys)
	if err != nil {
		return nil, err
	}

	sessions := m.sessions[userID]
	if sessions == nil {
		sessions = make(map[string]*Session)
		m.sessions[userID] = sessions
	}

	var otherPending int64
	for existingKey, session := range sessions {
		if existingKey != key && session.Length > session.Offset {
			otherPending += session.Length - session.Offset
		}
	}

	delta := length - oldSize
	if limit != nil && used+otherPending+delta > *limit {
		return nil, ExceededError(used, otherPending, delta, *limit)
	}

	session := &Session{Key: key, Length: length}
	sessions[key] = session
	return session, nil
}

// CheckTusChunk rechecks the cap immediately before a PATCH writes a chunk.
// The filesystem scan includes bytes already written to the partial target;
// the session's pending tail supplies the unwritten remainder.
func (m *Manager) CheckTusChunk(userID uint, limit *int64, fsys afero.Fs, _ string) error {
	if limit == nil {
		return nil
	}

	mu := m.UserLock(userID)
	mu.Lock()
	defer mu.Unlock()

	used, err := Usage(fsys)
	if err != nil {
		return err
	}

	pending := m.PendingLocked(userID)
	if used+pending > *limit {
		return ExceededError(used, pending, 0, *limit)
	}

	return nil
}

// SetTusOffset records the acknowledged offset after a successful chunk.
func (m *Manager) SetTusOffset(userID uint, key string, offset int64) {
	mu := m.UserLock(userID)
	mu.Lock()
	defer mu.Unlock()

	if session := m.sessions[userID][key]; session != nil && offset >= 0 {
		session.Offset = offset
	}
}

// EndTus removes accounting for a completed, deleted or expired upload.
func (m *Manager) EndTus(userID uint, key string) {
	mu := m.UserLock(userID)
	mu.Lock()
	defer mu.Unlock()

	delete(m.sessions[userID], key)
}

// CheckIncrementalLimit enforces a stream whose total length was not known
// in advance. usedBefore is the scan result before the temporary file was
// created and written is the number of bytes already streamed to it.
func CheckIncrementalLimit(limit *int64, usedBefore, written, additional int64) error {
	if limit == nil {
		return nil
	}

	projected := usedBefore + written + additional
	if projected > *limit {
		return ExceededError(usedBefore, written+additional, 0, *limit)
	}
	return nil
}
