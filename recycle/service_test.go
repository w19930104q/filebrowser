package recycle

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type memoryBackend struct {
	mu    sync.Mutex
	items map[string]*Item
}

func newMemoryBackend() *memoryBackend {
	return &memoryBackend{items: map[string]*Item{}}
}

func (b *memoryBackend) All() ([]*Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	items := make([]*Item, 0, len(b.items))
	for _, item := range b.items {
		copied := *item
		items = append(items, &copied)
	}
	return items, nil
}

func (b *memoryBackend) Get(id string) (*Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	item, ok := b.items[id]
	if !ok {
		return nil, fs.ErrNotExist
	}
	copied := *item
	return &copied, nil
}

func (b *memoryBackend) Save(item *Item) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	copied := *item
	b.items[item.ID] = &copied
	return nil
}

func (b *memoryBackend) Delete(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.items, id)
	return nil
}

func newTestService(t *testing.T, policy Config) (*Service, *memoryBackend, string) {
	t.Helper()
	backend := newMemoryBackend()
	root := filepath.Join(t.TempDir(), "recycle-root")
	service := NewService(NewStore(backend), func() (Config, error) { return policy, nil })
	service.Root = root
	return service, backend, t.TempDir()
}

func writeTestTree(t *testing.T, root string) string {
	t.Helper()
	src := filepath.Join(root, "photos")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(src, "a.txt"):        "hello recycle",
		filepath.Join(src, "sub", "b.bin"): string(bytes.Repeat([]byte{0x7f}, 4096)),
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}
	if err := os.Chtimes(filepath.Join(src, "a.txt"), time.Unix(1700000000, 0), time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	return src
}

func assertSameTree(t *testing.T, want, got string) {
	t.Helper()
	wantRegularFiles := 0
	err := filepath.WalkDir(want, func(wantPath string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(want, wantPath)
		if err != nil {
			return err
		}
		gotPath := filepath.Join(got, rel)
		wantInfo, err := entry.Info()
		if err != nil {
			return err
		}
		gotInfo, err := os.Lstat(gotPath)
		if err != nil {
			return err
		}
		if wantInfo.Mode().Type() != gotInfo.Mode().Type() {
			return fmt.Errorf("type mismatch for %s: %v vs %v", rel, wantInfo.Mode(), gotInfo.Mode())
		}
		if wantInfo.Mode().Perm() != gotInfo.Mode().Perm() {
			return fmt.Errorf("permission mismatch for %s: %o vs %o", rel, wantInfo.Mode().Perm(), gotInfo.Mode().Perm())
		}
		if entry.Type()&os.ModeSymlink != 0 {
			wantTarget, err := os.Readlink(wantPath)
			if err != nil {
				return err
			}
			gotTarget, err := os.Readlink(gotPath)
			if err != nil {
				return err
			}
			if wantTarget != gotTarget {
				return fmt.Errorf("symlink target mismatch for %s: %q vs %q", rel, wantTarget, gotTarget)
			}
			return nil
		}
		if entry.Type().IsRegular() {
			wantData, err := os.ReadFile(wantPath)
			if err != nil {
				return err
			}
			gotData, err := os.ReadFile(gotPath)
			if err != nil {
				return err
			}
			if !bytes.Equal(wantData, gotData) {
				return fmt.Errorf("content mismatch for %s", rel)
			}
			if wantInfo.Size() != gotInfo.Size() {
				return fmt.Errorf("size mismatch for %s: %d vs %d", rel, wantInfo.Size(), gotInfo.Size())
			}
			wantRegularFiles++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tree comparison failed: %v", err)
	}

	gotRegularFiles := 0
	if err := filepath.WalkDir(got, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			gotRegularFiles++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotRegularFiles != wantRegularFiles {
		t.Fatalf("restored tree has %d regular files, want %d", gotRegularFiles, wantRegularFiles)
	}
}

func TestDeleteMoveAndRestorePreservesTree(t *testing.T) {
	service, _, dataRoot := newTestService(t, Config{RetentionDays: 30})
	src := writeTestTree(t, dataRoot)
	goldenRoot := t.TempDir()
	golden := writeTestTree(t, goldenRoot)

	item, err := service.Delete(DeleteRequest{
		UserID:       7,
		Username:     "alice",
		OriginalPath: "/photos",
		SourcePath:   src,
	})
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if item.ID == "" || item.UserID != 7 || item.OriginalPath != "/photos" {
		t.Fatalf("unexpected item: %+v", item)
	}
	if item.Size <= 0 || !item.IsDir {
		t.Fatalf("directory item should be recorded as a directory with positive size: %+v", item)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Fatalf("source still exists or stat error: %v", err)
	}
	objectPath := service.ObjectPath(item)
	assertSameTree(t, golden, objectPath)

	restored, err := service.Restore(item.ID, src)
	if err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if restored.ID != item.ID {
		t.Fatalf("restored item ID = %q, want %q", restored.ID, item.ID)
	}
	assertSameTree(t, golden, src)
	if _, err := service.Get(item.ID); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("expected metadata to be removed after restore, got %v", err)
	}
	if _, err := os.Lstat(objectPath); !os.IsNotExist(err) {
		t.Fatalf("recycle object should move away after restore, stat error=%v", err)
	}
}

func TestRestoreConflictDoesNotOverwrite(t *testing.T) {
	service, _, dataRoot := newTestService(t, Config{RetentionDays: 30})
	source := filepath.Join(dataRoot, "note.txt")
	originalContent := []byte("deleted content")
	if err := os.WriteFile(source, originalContent, 0o640); err != nil {
		t.Fatal(err)
	}

	item, err := service.Delete(DeleteRequest{
		UserID:       1,
		Username:     "u",
		OriginalPath: "/note.txt",
		SourcePath:   source,
	})
	if err != nil {
		t.Fatal(err)
	}

	existingContent := []byte("existing replacement")
	if err := os.WriteFile(source, existingContent, 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = service.Restore(item.ID, source)
	var conflict *RestoreConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, ErrRestoreConflict) {
		t.Fatalf("expected RestoreConflictError, got %v", err)
	}
	if conflict.Path != "/note.txt" {
		t.Fatalf("conflict path = %q", conflict.Path)
	}

	got, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, existingContent) {
		t.Fatalf("existing data was changed: %q", got)
	}
	stillStored, err := os.ReadFile(service.ObjectPath(item))
	if err != nil {
		t.Fatalf("recycle item should remain available: %v", err)
	}
	if !bytes.Equal(stillStored, originalContent) {
		t.Fatalf("recycle content changed: %q", stillStored)
	}
	if _, err := service.Get(item.ID); err != nil {
		t.Fatalf("conflicting restore must not delete metadata: %v", err)
	}
}

func TestQuotaRejectsNewDeletionWithoutChangingSource(t *testing.T) {
	policy := Config{RetentionDays: 30, QuotaBytes: 20}
	service, _, dataRoot := newTestService(t, policy)

	first := filepath.Join(dataRoot, "first.txt")
	if err := os.WriteFile(first, []byte("0123456789"), 0o644); err != nil { // 10 bytes
		t.Fatal(err)
	}
	if _, err := service.Delete(DeleteRequest{UserID: 1, OriginalPath: "/first.txt", SourcePath: first}); err != nil {
		t.Fatalf("first deletion should fit quota: %v", err)
	}

	second := filepath.Join(dataRoot, "second.txt")
	if err := os.WriteFile(second, []byte("012345678901234"), 0o644); err != nil { // 15 bytes
		t.Fatal(err)
	}
	_, err := service.Delete(DeleteRequest{UserID: 1, OriginalPath: "/second.txt", SourcePath: second})
	var quotaErr *QuotaError
	if !errors.As(err, &quotaErr) || !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected QuotaError, got %v", err)
	}
	if quotaErr.LimitBytes != 20 || quotaErr.UsedBytes != 10 || quotaErr.NeededBytes != 15 {
		t.Fatalf("unexpected quota values: %+v", quotaErr)
	}
	data, err := os.ReadFile(second)
	if err != nil {
		t.Fatalf("rejected deletion must leave source intact: %v", err)
	}
	if string(data) != "012345678901234" {
		t.Fatalf("source content changed: %q", data)
	}
	items, err := service.List(0, true)
	if err != nil || len(items) != 1 {
		t.Fatalf("expected only the accepted item, items=%d err=%v", len(items), err)
	}
}

func TestCleanExpiredUsesCurrentRetention(t *testing.T) {
	service, backend, dataRoot := newTestService(t, Config{RetentionDays: 1})
	oldFile := filepath.Join(dataRoot, "old.txt")
	newFile := filepath.Join(dataRoot, "new.txt")
	if err := os.WriteFile(oldFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newFile, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldItem, err := service.Delete(DeleteRequest{UserID: 1, OriginalPath: "/old.txt", SourcePath: oldFile})
	if err != nil {
		t.Fatal(err)
	}
	newItem, err := service.Delete(DeleteRequest{UserID: 1, OriginalPath: "/new.txt", SourcePath: newFile})
	if err != nil {
		t.Fatal(err)
	}

	oldItem.DeletedAt = time.Now().Add(-48 * time.Hour)
	if err := backend.Save(oldItem); err != nil {
		t.Fatal(err)
	}

	removed, err := service.CleanExpired(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := service.Get(oldItem.ID); !errors.Is(err, ErrItemNotFound) {
		t.Fatalf("expired item metadata should be removed: %v", err)
	}
	if _, err := os.Lstat(service.ObjectPath(oldItem)); !os.IsNotExist(err) {
		t.Fatalf("expired object should be removed: %v", err)
	}
	if _, err := service.Get(newItem.ID); err != nil {
		t.Fatalf("recent item should remain: %v", err)
	}
}

func TestConcurrentDeleteSamePathHasOneOwner(t *testing.T) {
	service, _, dataRoot := newTestService(t, Config{RetentionDays: 30})
	source := filepath.Join(dataRoot, "same.txt")
	if err := os.WriteFile(source, []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}

	const count = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, count)
	wg.Add(count)
	for i := 0; i < count; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			_, results[i] = service.Delete(DeleteRequest{
				UserID:       1,
				OriginalPath: "/same.txt",
				SourcePath:   source,
			})
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	for _, err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("successful deletes = %d, want 1; errors=%v", successes, results)
	}
	items, err := service.List(0, true)
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%d err=%v", len(items), err)
	}
	if _, err := os.Lstat(source); !os.IsNotExist(err) {
		t.Fatalf("original should be gone: %v", err)
	}
	if _, err := os.Lstat(service.ObjectPath(items[0])); err != nil {
		t.Fatalf("recycle object missing: %v", err)
	}
}

func TestConcurrentRestoreSameItemCreatesOneCopy(t *testing.T) {
	service, _, dataRoot := newTestService(t, Config{RetentionDays: 30})
	source := filepath.Join(dataRoot, "restore-race.txt")
	if err := os.WriteFile(source, []byte("restore race"), 0o644); err != nil {
		t.Fatal(err)
	}
	item, err := service.Delete(DeleteRequest{UserID: 1, OriginalPath: "/restore-race.txt", SourcePath: source})
	if err != nil {
		t.Fatal(err)
	}

	const count = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, count)
	wg.Add(count)
	for i := 0; i < count; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			_, results[i] = service.Restore(item.ID, source)
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	for _, err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("successful restores = %d, want 1; errors=%v", successes, results)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("restored file missing: %v", err)
	}
	if string(data) != "restore race" {
		t.Fatalf("unexpected restored content %q", data)
	}
	items, err := service.List(0, true)
	if err != nil || len(items) != 0 {
		t.Fatalf("recycle metadata should be empty, items=%d err=%v", len(items), err)
	}
}

func TestConcurrentRestoreAndPurgeLinearize(t *testing.T) {
	for iteration := 0; iteration < 12; iteration++ {
		t.Run(fmt.Sprintf("iteration-%02d", iteration), func(t *testing.T) {
			service, _, dataRoot := newTestService(t, Config{RetentionDays: 30})
			source := filepath.Join(dataRoot, "race.txt")
			if err := os.WriteFile(source, []byte("race"), 0o644); err != nil {
				t.Fatal(err)
			}
			item, err := service.Delete(DeleteRequest{UserID: 1, OriginalPath: "/race.txt", SourcePath: source})
			if err != nil {
				t.Fatal(err)
			}

			var wg sync.WaitGroup
			var restoreErr, purgeErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, restoreErr = service.Restore(item.ID, source)
			}()
			go func() {
				defer wg.Done()
				purgeErr = service.Purge(item.ID)
			}()
			wg.Wait()

			items, err := service.List(0, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 0 {
				t.Fatalf("race left metadata: %+v", items)
			}
			_, targetStatErr := os.Lstat(source)
			targetExists := targetStatErr == nil
			if restoreErr == nil {
				if purgeErr == nil {
					t.Fatal("both restore and purge succeeded")
				}
				if !targetExists {
					t.Fatal("restore succeeded but target is missing")
				}
			} else if purgeErr == nil {
				if targetExists {
					t.Fatal("purge succeeded but original target exists")
				}
			} else {
				t.Fatalf("both operations failed: restore=%v purge=%v", restoreErr, purgeErr)
			}
		})
	}
}

func TestDeleteLargeDirectoryUsesFastMove(t *testing.T) {
	service, _, dataRoot := newTestService(t, Config{RetentionDays: 30})
	// Keep the recycle root on the same temporary filesystem as the source.
	service.Root = filepath.Join(dataRoot, ".recycle")
	largeDir := filepath.Join(dataRoot, "large-dir")
	if err := os.MkdirAll(largeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const fileCount = 50000
	for i := 0; i < fileCount; i++ {
		name := filepath.Join(largeDir, fmt.Sprintf("file-%05d.txt", i))
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	item, err := service.Delete(DeleteRequest{
		UserID:       1,
		OriginalPath: "/large-dir",
		SourcePath:   largeDir,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("delete 50k-file directory failed: %v", err)
	}
	t.Logf("delete of %d files took %s", fileCount, elapsed)
	if elapsed > 5*time.Second {
		t.Fatalf("same-filesystem delete took %s; expected a directory rename plus metadata accounting", elapsed)
	}

	count := 0
	if err := filepath.WalkDir(service.ObjectPath(item), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			count++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != fileCount {
		t.Fatalf("recycled file count = %d, want %d", count, fileCount)
	}
}
