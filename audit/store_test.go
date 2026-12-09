package audit

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// openAt opens a store at path and registers its cleanup. Passing a path
// from a previously closed store exercises persistence across restarts.
func openAt(t *testing.T, path string, maxEntries int64) *Store {
	t.Helper()
	s, err := Open(path, maxEntries)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "audit.db")
}

func mustTotal(t *testing.T, s *Store, f Filter) int {
	t.Helper()
	res, err := s.Query(f)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	return res.Total
}

func TestWriteQueryAndPersistence(t *testing.T) {
	path := newPath(t)

	s := openAt(t, path, 0)
	s.Log(&Event{Actor: "alice", Action: ActionLogin, IP: "10.0.0.1"})
	s.Log(&Event{Actor: "bob", Action: ActionFileCreate, Path: "/docs/a.txt", IP: "10.0.0.2"})
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Reopen: records must survive a restart.
	s = openAt(t, path, 0)
	res, err := s.Query(Filter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if res.Total != 2 || len(res.Events) != 2 {
		t.Fatalf("expected 2 events, got total=%d len=%d", res.Total, len(res.Events))
	}
	// Newest first.
	if res.Events[0].Actor != "bob" || res.Events[1].Actor != "alice" {
		t.Fatalf("expected newest-first order, got %v then %v", res.Events[0].Actor, res.Events[1].Actor)
	}
	if res.Events[0].ID == 0 || res.Events[0].Time.IsZero() {
		t.Fatalf("expected ID and time to be populated: %+v", res.Events[0])
	}
}

func TestConcurrentWritesAreNotLost(t *testing.T) {
	path := newPath(t)
	s := openAt(t, path, 0)

	const goroutines = 50
	const perGoroutine = 20

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				s.Log(&Event{
					Actor:  fmt.Sprintf("user-%d", g),
					Action: ActionFileCreate,
					Path:   fmt.Sprintf("/f/%d/%d", g, i),
					IP:     "127.0.0.1",
				})
			}
		}(g)
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s = openAt(t, path, 0)
	if got := mustTotal(t, s, Filter{}); got != goroutines*perGoroutine {
		t.Fatalf("expected %d events, got %d", goroutines*perGoroutine, got)
	}
}

func TestRetentionDropsOldest(t *testing.T) {
	path := newPath(t)
	s := openAt(t, path, 100)

	for i := 0; i < 250; i++ {
		s.Log(&Event{Actor: "alice", Action: ActionFileCreate, Path: fmt.Sprintf("/f/%03d", i)})
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s = openAt(t, path, 100)
	res, err := s.Query(Filter{Page: 1, PageSize: 200})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if res.Total != 100 {
		t.Fatalf("expected 100 retained events, got %d", res.Total)
	}
	// Newest first: /f/249 ... /f/150. The oldest 150 must be gone.
	if res.Events[0].Path != "/f/249" {
		t.Fatalf("expected newest /f/249, got %s", res.Events[0].Path)
	}
	if res.Events[len(res.Events)-1].Path != "/f/150" {
		t.Fatalf("expected oldest retained /f/150, got %s", res.Events[len(res.Events)-1].Path)
	}
}

func TestSetMaxEntriesTrimsExisting(t *testing.T) {
	path := newPath(t)
	s := openAt(t, path, 0)
	for i := 0; i < 500; i++ {
		s.Log(&Event{Actor: "alice", Action: ActionUpload, Path: fmt.Sprintf("/u/%d", i)})
	}
	// Flush before lowering the cap.
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s = openAt(t, path, 0)
	s.SetMaxEntries(100)

	deadline := time.Now().Add(5 * time.Second)
	for {
		n, err := s.Count()
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		if n == 100 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention not enforced, count=%d", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestQueryFilters(t *testing.T) {
	path := newPath(t)
	s := openAt(t, path, 0)

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	events := []*Event{
		{Actor: "alice", Action: ActionLogin, IP: "1.1.1.1", Time: base},
		{Actor: "alice", Action: ActionFileCreate, Path: "/docs/a.txt", IP: "1.1.1.1", Time: base.Add(time.Hour)},
		{Actor: "alice", Action: ActionFileDelete, Path: "/docs/b.txt", IP: "1.1.1.1", Time: base.Add(2 * time.Hour)},
		{Actor: "bob", Action: ActionFileCreate, Path: "/docs/c.txt", IP: "2.2.2.2", Time: base.Add(3 * time.Hour)},
		{Actor: "bob", Action: ActionFileCreate, Path: "/pics/d.png", IP: "2.2.2.2", Time: base.Add(4 * time.Hour)},
	}
	for _, ev := range events {
		s.Log(ev)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s = openAt(t, path, 0)

	if got := mustTotal(t, s, Filter{Actor: "alice"}); got != 3 {
		t.Fatalf("actor filter: expected 3, got %d", got)
	}
	if got := mustTotal(t, s, Filter{Action: ActionFileCreate}); got != 3 {
		t.Fatalf("action filter: expected 3, got %d", got)
	}
	if got := mustTotal(t, s, Filter{PathPrefix: "/docs"}); got != 3 {
		t.Fatalf("path prefix filter: expected 3, got %d", got)
	}
	if got := mustTotal(t, s, Filter{Actor: "bob", PathPrefix: "/docs"}); got != 1 {
		t.Fatalf("combined filter: expected 1, got %d", got)
	}
	if got := mustTotal(t, s, Filter{
		From: base.Add(90 * time.Minute),
		To:   base.Add(210 * time.Minute),
	}); got != 2 {
		t.Fatalf("time range filter: expected 2, got %d", got)
	}

	// Pagination: newest first, page 2 of size 2 over 5 events.
	res, err := s.Query(Filter{Page: 2, PageSize: 2})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if res.Total != 5 || len(res.Events) != 2 {
		t.Fatalf("pagination: expected total=5 len=2, got total=%d len=%d", res.Total, len(res.Events))
	}
	if res.Events[0].Path != "/docs/b.txt" || res.Events[1].Path != "/docs/a.txt" {
		t.Fatalf("pagination order wrong: %s, %s", res.Events[0].Path, res.Events[1].Path)
	}
}

// TestQueryPerformanceWith100k seeds 100k records and asserts that fetching
// the newest 500 stays well under one second.
func TestQueryPerformanceWith100k(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 100k-record performance test in short mode")
	}

	path := newPath(t)
	s := openAt(t, path, 0)
	for i := 0; i < 100_000; i++ {
		s.Log(&Event{
			Actor:  fmt.Sprintf("user-%d", i%100),
			Action: ActionFileCreate,
			Path:   fmt.Sprintf("/dir/%d/file-%d", i%50, i),
			IP:     "192.168.0.1",
		})
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s = openAt(t, path, 0)

	start := time.Now()
	res, err := s.Query(Filter{Page: 1, PageSize: 500})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(res.Events) != 500 || res.Total != 100_000 {
		t.Fatalf("expected 500 of 100k, got %d of %d", len(res.Events), res.Total)
	}
	if elapsed > time.Second {
		t.Fatalf("latest-500 query took %v, want < 1s", elapsed)
	}
	t.Logf("latest-500 query over 100k records took %v", elapsed)
}

// TestLogOverheadWith100k ensures that with 100k records already stored,
// recording a new event (the only thing added to hot paths such as file
// creation) is cheap.
func TestLogOverheadWith100k(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 100k-record performance test in short mode")
	}

	s := openAt(t, newPath(t), 0)
	for i := 0; i < 100_000; i++ {
		s.Log(&Event{Actor: "alice", Action: ActionFileCreate, Path: fmt.Sprintf("/f/%d", i)})
	}

	start := time.Now()
	for i := 0; i < 1000; i++ {
		s.Log(&Event{Actor: "alice", Action: ActionFileCreate, Path: fmt.Sprintf("/g/%d", i)})
	}
	elapsed := time.Since(start)

	if avg := elapsed / 1000; avg > time.Millisecond {
		t.Fatalf("average Log latency %v, want < 1ms", avg)
	}
	t.Logf("1000 Log calls with 100k records stored took %v total", elapsed)
}
