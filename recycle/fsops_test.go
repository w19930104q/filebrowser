package recycle

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestMoveTreeCrossDeviceCopiesPreservingTree(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cross-device test uses Linux stat device IDs")
	}

	sourceRoot := t.TempDir()
	source := writeTestTree(t, sourceRoot)

	const shmRoot = "/dev/shm"
	shmInfo, err := os.Stat(shmRoot)
	if err != nil || !shmInfo.IsDir() {
		t.Skipf("/dev/shm unavailable: %v", err)
	}
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	sourceDevice := sourceInfo.Sys().(*syscall.Stat_t).Dev
	shmDevice := shmInfo.Sys().(*syscall.Stat_t).Dev
	if sourceDevice == shmDevice {
		t.Skip("temporary source and /dev/shm are on the same device")
	}

	destinationParent := filepath.Join(shmRoot, fmt.Sprintf("filebrowser-recycle-test-%d", time.Now().UnixNano()))
	destination := filepath.Join(destinationParent, "photos")
	t.Cleanup(func() { _ = os.RemoveAll(destinationParent) })

	if err := moveTree(source, destination, false); err != nil {
		t.Fatalf("cross-device move failed: %v", err)
	}
	if _, err := os.Lstat(source); !os.IsNotExist(err) {
		t.Fatalf("source should be removed only after successful copy, stat error=%v", err)
	}

	goldenRoot := t.TempDir()
	golden := writeTestTree(t, goldenRoot)
	assertSameTree(t, golden, destination)
}

func TestCopyFailureLeavesSourceIntact(t *testing.T) {
	sourceRoot := t.TempDir()
	source := writeTestTree(t, sourceRoot)

	blockerDir := t.TempDir()
	blocker := filepath.Join(blockerDir, "existing-file")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := copyTreePreserving(source, blocker); err == nil {
		t.Fatal("expected copy to fail when destination is an existing regular file")
	}
	if _, err := os.Lstat(filepath.Join(source, "a.txt")); err != nil {
		t.Fatalf("source file must remain after copy failure: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(source, "sub", "b.bin")); err != nil {
		t.Fatalf("source subtree must remain after copy failure: %v", err)
	}
}

func TestMoveTreeNoReplaceRefusesExistingDestination(t *testing.T) {
	sourceRoot := t.TempDir()
	source := filepath.Join(sourceRoot, "source.txt")
	if err := os.WriteFile(source, []byte("recycled"), 0o644); err != nil {
		t.Fatal(err)
	}
	destinationRoot := t.TempDir()
	destination := filepath.Join(destinationRoot, "target.txt")
	if err := os.WriteFile(destination, []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := moveTree(source, destination, true)
	if err == nil {
		t.Fatal("expected no-replace move to fail when destination exists")
	}
	if !os.IsExist(err) {
		t.Fatalf("expected an existence error, got %v", err)
	}
	existing, err := os.ReadFile(destination)
	if err != nil || string(existing) != "existing" {
		t.Fatalf("existing destination was modified: %q err=%v", existing, err)
	}
	recycled, err := os.ReadFile(source)
	if err != nil || string(recycled) != "recycled" {
		t.Fatalf("source should remain after rejected move: %q err=%v", recycled, err)
	}
}
