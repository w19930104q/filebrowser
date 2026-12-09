package search_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"

	"github.com/filebrowser/filebrowser/v2/files"
	"github.com/filebrowser/filebrowser/v2/search"
)

const (
	scaleFileCount = 20_000
	scaleFileBytes = 200_000
	scaleMarker    = "SCALE_QUERY_TARGET_下午三点"
)

// TestScalePerformance is opt-in because it creates a multi-gigabyte tree.
// Run with:
//
//	SEARCH_SCALE_TEST=1 SEARCH_SCALE_ASSERT=1 go test ./search -run TestScalePerformance -v -timeout 10m
func TestScalePerformance(t *testing.T) {
	if os.Getenv("SEARCH_SCALE_TEST") == "" {
		t.Skip("set SEARCH_SCALE_TEST=1 to run the 20k-file/4GB scale check")
	}

	root := os.Getenv("SEARCH_SCALE_DIR")
	if root == "" {
		root = filepath.Join(os.TempDir(), "filebrowser-search-scale-4gb")
	}
	if err := os.MkdirAll(filepath.Join(root, "files"), 0o755); err != nil {
		t.Fatal(err)
	}

	if os.Getenv("SEARCH_SCALE_REUSE") != "1" {
		t.Logf("generating %d files totaling about 4GB under %s", scaleFileCount, root)
		pattern := []byte("scale content line with ordinary source-like text 0123456789\n")
		block := bytes.Repeat(pattern, (scaleFileBytes+len(pattern)-1)/len(pattern))
		block = block[:scaleFileBytes]
		for i := 0; i < scaleFileCount; i++ {
			name := filepath.Join(root, "files", fmt.Sprintf("file-%05d.txt", i))
			if err := os.WriteFile(name, block, 0o644); err != nil {
				t.Fatalf("write scale file %d: %v", i, err)
			}
			if i%2000 == 0 {
				t.Logf("generated %d/%d", i, scaleFileCount)
			}
		}
		if err := os.WriteFile(filepath.Join(root, "target-query.txt"), []byte("target line: "+scaleMarker+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var fsys afero.Fs
	if os.Getenv("SEARCH_SCALE_SCOPED") == "1" {
		fsys = files.NewScopedFs(afero.NewOsFs(), root)
	} else {
		fsys = afero.NewBasePathFs(afero.NewOsFs(), root)
	}
	search.ResetDefaultRegistry()
	checker := allowAllChecker{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	run := func(query string) (int, time.Duration) {
		t.Helper()
		count := 0
		start := time.Now()
		err := search.Search(ctx, fsys, "/", query, checker, func(string, os.FileInfo) error {
			count++
			return nil
		})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("scale search failed: %v", err)
		}
		return count, elapsed
	}

	runtime.GC()
	firstCount, firstDuration := run(scaleMarker)
	peakRSS := readPeakRSSMB(t)
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	t.Logf("first: count=%d duration=%s peakRSS=%.1fMB heapAlloc=%.1fMB sys=%.1fMB",
		firstCount, firstDuration, peakRSS, float64(mem.HeapAlloc)/1024/1024, float64(mem.Sys)/1024/1024)
	if firstCount != 1 {
		t.Fatalf("expected exactly one marker hit, got %d", firstCount)
	}

	secondCount, secondDuration := run(scaleMarker)
	t.Logf("second identical query: count=%d duration=%s", secondCount, secondDuration)
	if secondCount != 1 {
		t.Fatalf("expected cached marker hit count=1, got %d", secondCount)
	}

	if os.Getenv("SEARCH_SCALE_ASSERT") == "1" {
		if firstDuration > 2*time.Second {
			t.Errorf("first search took %s, want <= 2s", firstDuration)
		}
		if secondDuration > 200*time.Millisecond {
			t.Errorf("repeat search took %s, want <= 200ms", secondDuration)
		}
		if peakRSS > 256 {
			t.Errorf("peak RSS %.1fMB exceeds 256MB", peakRSS)
		}
	}
}

func readPeakRSSMB(t *testing.T) float64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skipf("cannot read /proc/self/status: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			kb, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			return kb / 1024
		}
	}
	t.Skip("VmHWM not found")
	return 0
}
