package search_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"

	"github.com/filebrowser/filebrowser/v2/search"
)

type allowAllChecker struct{}

func (allowAllChecker) Check(string) bool { return true }

type checkerFunc func(string) bool

func (f checkerFunc) Check(path string) bool { return f(path) }

type faultyOpenFS struct {
	afero.Fs
	denied map[string]bool
}

func (f *faultyOpenFS) Open(name string) (afero.File, error) {
	if f.denied[name] {
		return nil, errors.New("simulated open failure")
	}
	return f.Fs.Open(name)
}

func newTestFS(t *testing.T) (string, afero.Fs) {
	t.Helper()
	search.ResetDefaultRegistry()
	root := t.TempDir()
	return root, afero.NewBasePathFs(afero.NewOsFs(), root)
}

func writeTestFile(t *testing.T, fsys afero.Fs, name, content string) {
	t.Helper()
	if err := fsys.MkdirAll(path.Dir(name), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path.Dir(name), err)
	}
	if err := afero.WriteFile(fsys, name, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func searchPaths(t *testing.T, fsys afero.Fs, scope, query string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var paths []string
	err := search.Search(ctx, fsys, scope, query, allowAllChecker{}, func(path string, _ os.FileInfo) error {
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		t.Fatalf("Search(%q): %v", query, err)
	}
	sort.Strings(paths)
	return paths
}

func assertPaths(t *testing.T, got []string, want ...string) {
	t.Helper()
	wantSorted := append([]string(nil), want...)
	sort.Strings(wantSorted)
	if !slices.Equal(got, wantSorted) {
		t.Fatalf("search paths mismatch\ngot:  %v\nwant: %v", got, wantSorted)
	}
}

func TestSearchContentMatchesChinese(t *testing.T) {
	_, fsys := newTestFS(t)

	writeTestFile(t, fsys, "/meeting.txt", "今天下午三点开会，请提前十分钟到会议室。")
	writeTestFile(t, fsys, "/notes.md", "备忘：下午三点同步项目进度。")
	writeTestFile(t, fsys, "/code/main.go", "package main\n// 下午三点做代码评审\nfunc main() {}\n")
	writeTestFile(t, fsys, "/data.csv", "time,event\n15:00,下午三点会议\n")
	writeTestFile(t, fsys, "/binary/secret.bin", string(append([]byte{0x00, 0x01, 0x02}, []byte("下午三点")...)))

	got := searchPaths(t, fsys, "/", "下午三点")
	assertPaths(t, got, "code/main.go", "data.csv", "meeting.txt", "notes.md")
	if slices.Contains(got, "binary/secret.bin") {
		t.Fatalf("binary file with NUL byte was searched as text: %v", got)
	}
}

func TestSearchReflectsCreateRewriteDeleteAndRename(t *testing.T) {
	_, fsys := newTestFS(t)

	writeTestFile(t, fsys, "/doc.txt", "旧内容：下午三点讨论。")
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"), "doc.txt")

	// Rewriting an existing file must invalidate the identical query cache.
	writeTestFile(t, fsys, "/doc.txt", "新内容：上午九点讨论预算。")
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"))

	// A newly created file with the keyword is visible immediately.
	writeTestFile(t, fsys, "/new.txt", "刚创建：下午三点发布。")
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"), "new.txt")

	// Deletion removes both filename and content hits.
	if err := fsys.Remove("/new.txt"); err != nil {
		t.Fatal(err)
	}
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"))

	// Rename preserves content but changes the returned virtual path.
	writeTestFile(t, fsys, "/old-name.txt", "重命名内容：下午三点。")
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"), "old-name.txt")
	if err := fsys.Rename("/old-name.txt", "/new-name.txt"); err != nil {
		t.Fatal(err)
	}
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"), "new-name.txt")
	if got := searchPaths(t, fsys, "/", "old-name"); len(got) != 0 {
		t.Fatalf("old filename still matched after rename: %v", got)
	}

	// Deleting the renamed file makes the result disappear immediately.
	if err := fsys.Remove("/new-name.txt"); err != nil {
		t.Fatal(err)
	}
	assertPaths(t, searchPaths(t, fsys, "/", "下午三点"))
}

func TestSearchFilenameBehaviorAndTypeFilters(t *testing.T) {
	_, fsys := newTestFS(t)

	writeTestFile(t, fsys, "/report.txt", "content does not contain the file name")
	assertPaths(t, searchPaths(t, fsys, "/", "report"), "report.txt")

	writeTestFile(t, fsys, "/images/cat.jpg", string([]byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}))
	writeTestFile(t, fsys, "/images/cat.png", string([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}))
	writeTestFile(t, fsys, "/docs/cat.txt", "cat filename filter")

	assertPaths(t, searchPaths(t, fsys, "/", "type:image cat"), "images/cat.jpg", "images/cat.png")
	assertPaths(t, searchPaths(t, fsys, "/", "type:txt cat"), "docs/cat.txt")

	writeTestFile(t, fsys, "/filtered.txt", "类型过滤后的内容：下午三点。")
	writeTestFile(t, fsys, "/filtered.jpg", string(append([]byte{0xff, 0xd8}, []byte("下午三点")...)))
	assertPaths(t, searchPaths(t, fsys, "/", "type:txt 下午三点"), "filtered.txt")

	writeTestFile(t, fsys, "/case.txt", "The quick BROWN fox.")
	assertPaths(t, searchPaths(t, fsys, "/", "brown"), "case.txt")
	assertPaths(t, searchPaths(t, fsys, "/", "case:sensitive BROWN"), "case.txt")
	assertPaths(t, searchPaths(t, fsys, "/", "case:sensitive brown"))

	writeTestFile(t, fsys, "/phrase.txt", "one two three")
	assertPaths(t, searchPaths(t, fsys, "/", `"one two"`), "phrase.txt")
}

func TestSearchContinuesWhenOneFileCannotOpen(t *testing.T) {
	search.ResetDefaultRegistry()
	mem := afero.NewMemMapFs()
	fsys := &faultyOpenFS{
		Fs:     mem,
		denied: map[string]bool{"/bad.txt": true},
	}
	writeTestFile(t, mem, "/good.txt", "shared keyword is here")
	writeTestFile(t, mem, "/bad.txt", "shared keyword is also here")

	assertPaths(t, searchPaths(t, fsys, "/", "shared keyword"), "good.txt")
}

func TestSearchLargeTextMatchesAcrossChunkBoundary(t *testing.T) {
	_, fsys := newTestFS(t)
	marker := "UNIQUE_LARGE_MARKER_下午三点"
	content := append(bytes.Repeat([]byte("a"), 1<<20+16), []byte(marker)...)
	writeTestFile(t, fsys, "/large.txt", string(content))

	assertPaths(t, searchPaths(t, fsys, "/", marker), "large.txt")
}

func TestSearchConcurrentRewrite(t *testing.T) {
	_, fsys := newTestFS(t)
	const target = "下午三点"
	path := "/concurrent.txt"
	writeTestFile(t, fsys, path, "initial "+target)

	stop := make(chan struct{})
	var writers sync.WaitGroup
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				writeTestFile(t, fsys, path, "version A "+target+" content")
			} else {
				writeTestFile(t, fsys, path, "version B 上午九点其他内容")
			}
			time.Sleep(time.Millisecond)
		}
	}()

	var searchers sync.WaitGroup
	errCh := make(chan error, 16)
	checker := allowAllChecker{}
	for range 4 {
		searchers.Add(1)
		go func() {
			defer searchers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := search.Search(ctx, fsys, "/", target, checker, func(string, os.FileInfo) error {
					return nil
				})
				cancel()
				if err != nil && !errors.Is(err, context.Canceled) {
					select {
					case errCh <- err:
					default:
					}
					return
				}
			}
		}()
	}

	time.Sleep(300 * time.Millisecond)
	close(stop)
	writers.Wait()
	searchers.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent search failed: %v", err)
		}
	}

	finalContent := "FINAL_CONSISTENT_MARKER " + target
	writeTestFile(t, fsys, path, finalContent)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if paths := searchPaths(t, fsys, "/", "FINAL_CONSISTENT_MARKER "+target); slices.Contains(paths, "concurrent.txt") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("final concurrent rewrite was not immediately searchable")
}

func TestSearchScopeIsRespected(t *testing.T) {
	_, fsys := newTestFS(t)
	writeTestFile(t, fsys, "/root.txt", "scope keyword")
	writeTestFile(t, fsys, "/sub/inside.txt", "scope keyword")

	assertPaths(t, searchPaths(t, fsys, "/sub", "scope keyword"), "inside.txt")
	assertPaths(t, searchPaths(t, fsys, "/", "scope keyword"), "root.txt", "sub/inside.txt")
}

func TestSearchAppliesCheckerBeforeContentRead(t *testing.T) {
	_, fsys := newTestFS(t)
	writeTestFile(t, fsys, "/allowed.txt", "checker keyword in allowed file")
	writeTestFile(t, fsys, "/secret.txt", "checker keyword in denied file")

	checker := checkerFunc(func(path string) bool {
		return path != "/secret.txt"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var paths []string
	err := search.Search(ctx, fsys, "/", "checker keyword", checker, func(path string, _ os.FileInfo) error {
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPaths(t, paths, "allowed.txt")
}

func TestSearchContentUsesResolvedSymlinkAndSkipsBrokenLink(t *testing.T) {
	root, fsys := newTestFS(t)
	writeTestFile(t, fsys, "/target.txt", "symlink content keyword 下午三点")

	if err := os.Symlink(filepath.Join(root, "target.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "missing.txt"), filepath.Join(root, "broken-link.txt")); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}

	assertPaths(t, searchPaths(t, fsys, "/", "symlink content keyword"), "link.txt", "target.txt")
}
