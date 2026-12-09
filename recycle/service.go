package recycle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ConfigProvider returns the current administrator policy. It is read on every
// state-changing operation so settings changes take effect without restart.
type ConfigProvider func() (Config, error)

// DeleteRequest identifies the live filesystem object to move into a user's
// independent recycle bin. SourcePath is the host filesystem path;
// OriginalPath is the slash-separated path relative to the user's scope and is
// used for restoration and share invalidation.
type DeleteRequest struct {
	UserID       uint
	Username     string
	OriginalPath string
	SourcePath   string
}

// Service coordinates recycle metadata, physical storage and concurrent
// lifecycle operations. The mutex serializes state transitions in one File
// Browser process. Bolt metadata and the filesystem operations below also use
// unique item IDs and explicit existence checks so duplicate requests cannot
// create two restored copies.
type Service struct {
	Store          *Store
	Root           string
	ConfigProvider ConfigProvider

	mu sync.Mutex
}

func NewService(store *Store, provider ConfigProvider) *Service {
	return &Service{Store: store, ConfigProvider: provider}
}

// RootDir returns the physical recycle root, falling back to a temporary
// location for unit tests that construct the service without a server root.
func (s *Service) RootDir() string {
	if s.Root != "" {
		return s.Root
	}
	return filepath.Join(os.TempDir(), DirName)
}

func (s *Service) BinRoot(userID uint) string {
	return filepath.Join(s.RootDir(), "users", uintToString(userID))
}

// ObjectPath returns the physical path containing one recycled item's complete
// tree.
func (s *Service) ObjectPath(item *Item) string {
	if item.ObjectRel != "" {
		return filepath.Join(s.BinRoot(item.UserID), filepath.FromSlash(item.ObjectRel))
	}
	return filepath.Join(s.BinRoot(item.UserID), "objects", item.ID)
}

func (s *Service) Config() (Config, error) {
	if s.ConfigProvider == nil {
		return Config{RetentionDays: DefaultRetentionDays}, nil
	}
	cfg, err := s.ConfigProvider()
	if err != nil {
		return Config{}, err
	}
	if cfg.RetentionDays == 0 || cfg.RetentionDays < 0 {
		cfg.RetentionDays = DefaultRetentionDays
	}
	return cfg, nil
}

func (s *Service) List(userID uint, allUsers bool) ([]*Item, error) {
	items, err := s.Store.All()
	if err != nil {
		return nil, err
	}
	if allUsers || userID == 0 {
		return items, nil
	}
	result := make([]*Item, 0, len(items))
	for _, item := range items {
		if item.UserID == userID {
			result = append(result, item)
		}
	}
	return result, nil
}

func (s *Service) Get(id string) (*Item, error) {
	return s.Store.Get(id)
}

// Delete moves the requested live object into the recycle bin and records its
// restore metadata.
func (s *Service) Delete(req DeleteRequest) (*Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	originalPath := normalizeVirtualPath(req.OriginalPath)
	if originalPath == "/" {
		return nil, errors.New("the root directory cannot be deleted")
	}
	if req.UserID == 0 {
		return nil, errors.New("recycle item requires an owning user")
	}

	sourceInfo, err := os.Lstat(req.SourcePath)
	if err != nil {
		return nil, err
	}

	cfg, err := s.Config()
	if err != nil {
		return nil, err
	}

	size, err := measureTreeSize(req.SourcePath, sourceInfo)
	if err != nil {
		return nil, err
	}

	items, err := s.Store.All()
	if err != nil {
		return nil, err
	}
	var used int64
	for _, item := range items {
		used += item.Size
	}
	if cfg.QuotaBytes > 0 && used+size > cfg.QuotaBytes {
		return nil, &QuotaError{
			LimitBytes:  cfg.QuotaBytes,
			UsedBytes:   used,
			NeededBytes: size,
		}
	}

	id, err := newItemID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	item := &Item{
		ID:           id,
		UserID:       req.UserID,
		Username:     req.Username,
		OriginalPath: originalPath,
		OriginalName: filepath.Base(originalPath),
		ObjectRel:    filepath.ToSlash(filepath.Join("objects", id)),
		IsDir:        sourceInfo.IsDir(),
		Size:         size,
		DeletedAt:    now,
		ExpiresAt:    now.Add(cfg.Retention()),
	}

	objectPath := s.ObjectPath(item)
	if err := os.MkdirAll(filepath.Dir(objectPath), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(objectPath); err == nil {
		return nil, ErrItemNotFound
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if err := moveTree(req.SourcePath, objectPath, false); err != nil {
		return nil, err
	}

	if err := s.Store.Save(item); err != nil {
		// The metadata write failed after the physical move. Move the tree
		// back so the user's data remains at its original location and no
		// orphaned recycle object is reported as a successful deletion.
		if rollbackErr := moveTree(objectPath, req.SourcePath, false); rollbackErr != nil {
			log.Printf("recycle: failed to roll back object %s after metadata error: %v", id, rollbackErr)
		}
		return nil, err
	}

	return item, nil
}

// Restore moves one recycled item back to targetPath. targetPath is the host
// path corresponding to item.OriginalPath in the requesting user's filesystem.
// An existing target causes an explicit conflict and leaves the recycle item
// untouched.
func (s *Service) Restore(id, targetPath string) (*Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	item, err := s.Store.Get(id)
	if err != nil {
		return nil, err
	}

	if _, err := os.Lstat(targetPath); err == nil {
		return nil, &RestoreConflictError{Path: item.OriginalPath}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0o750); err != nil {
		return nil, err
	}

	objectPath := s.ObjectPath(item)
	if _, err := os.Lstat(objectPath); err != nil {
		return nil, err
	}

	if err := moveTree(objectPath, targetPath, true); err != nil {
		if os.IsExist(err) {
			return nil, &RestoreConflictError{Path: item.OriginalPath}
		}
		return nil, err
	}

	if err := s.Store.Delete(item.ID); err != nil {
		// Try to return the restored tree to the bin. If this rollback fails,
		// the item record remains and an operator can recover the object; the
		// normal success path has no duplicate metadata.
		if rollbackErr := moveTree(targetPath, objectPath, false); rollbackErr != nil {
			log.Printf("recycle: failed to roll back restore %s: %v", id, rollbackErr)
			return nil, err
		}
		return nil, err
	}

	return item, nil
}

// Purge permanently removes one item and its physical tree.
func (s *Service) Purge(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.purgeLocked(id)
}

func (s *Service) purgeLocked(id string) error {
	item, err := s.Store.Get(id)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(s.ObjectPath(item)); err != nil {
		return err
	}
	return s.Store.Delete(item.ID)
}

// PurgeUser permanently removes every item owned by userID and returns the
// number of removed items.
func (s *Service) PurgeUser(userID uint) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	items, err := s.Store.FindByUserID(userID)
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs []error
	for _, item := range items {
		if err := s.purgeLocked(item.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// PurgeAll permanently removes every recycle item.
func (s *Service) PurgeAll() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	items, err := s.Store.All()
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs []error
	for _, item := range items {
		if err := s.purgeLocked(item.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// CleanExpired removes items whose deletion age exceeds the current retention
// policy. It is safe to call from the janitor and an administrative endpoint.
func (s *Service) CleanExpired(now time.Time) (int, error) {
	cfg, err := s.Config()
	if err != nil {
		return 0, err
	}
	cutoff := now.Add(-cfg.Retention())

	s.mu.Lock()
	defer s.mu.Unlock()

	items, err := s.Store.All()
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs []error
	for _, item := range items {
		if item.DeletedAt.After(cutoff) {
			continue
		}
		if err := s.purgeLocked(item.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// RunJanitor runs an immediate cleanup and then periodically removes expired
// items until ctx is canceled.
func (s *Service) RunJanitor(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	if _, err := s.CleanExpired(time.Now()); err != nil {
		log.Printf("recycle: initial cleanup failed: %v", err)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.CleanExpired(time.Now()); err != nil {
				log.Printf("recycle: periodic cleanup failed: %v", err)
			}
		}
	}
}

func measureTreeSize(root string, info os.FileInfo) (int64, error) {
	if !info.IsDir() {
		return info.Size(), nil
	}

	var total int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type().IsRegular() {
			fileInfo, err := entry.Info()
			if err != nil {
				return err
			}
			total += fileInfo.Size()
		}
		return nil
	})
	return total, err
}

func normalizeVirtualPath(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	if path == "" {
		return "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return filepath.ToSlash(filepath.Clean(path))
}

func newItemID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func uintToString(v uint) string {
	return strconv.FormatUint(uint64(v), 10)
}
