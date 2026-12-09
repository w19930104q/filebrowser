package fbhttp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/filebrowser/filebrowser/v2/audit"
	"github.com/filebrowser/filebrowser/v2/diskcache"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/storage"
	"github.com/filebrowser/filebrowser/v2/users"
)

// TestAuditDoesNotSlowDownFileCreates measures the wall-clock cost of
// creating many small files through the resource handler with and without
// auditing, on an audit database that already holds 100k records. The
// audited path must stay within 2x of the baseline.
func TestAuditDoesNotSlowDownFileCreates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping audit overhead benchmark in short mode")
	}

	const creates = 1000
	key := []byte("test-signing-key")
	perm := users.Permissions{Create: true, Modify: true}
	baseline := measureCreates(t, scopedUserStorage(t, t.TempDir(), perm, key), key, perm, creates, "plain")

	auditedStorage := scopedUserStorage(t, t.TempDir(), perm, key)
	s, err := audit.Open(filepath.Join(t.TempDir(), "audit.db"), 0)
	if err != nil {
		t.Fatalf("failed to open audit store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	auditedStorage.Audit = s

	// Seed 100k historical records so the measurement happens at the
	// required scale.
	for i := 0; i < 100_000; i++ {
		s.Log(&audit.Event{Actor: "someone", Action: audit.ActionFileCreate, Path: fmt.Sprintf("/old/%d", i)})
	}
	waitForAuditCount(t, s, 100_000)

	audited := measureCreates(t, auditedStorage, key, perm, creates, "audited")

	t.Logf("baseline: %v, audited: %v (%.2fx)", baseline, audited, float64(audited)/float64(baseline))
	if audited > 2*baseline {
		t.Fatalf("auditing slowed file creates by %.2fx, want <= 2x (baseline %v, audited %v)",
			float64(audited)/float64(baseline), baseline, audited)
	}

	// Every create must have been recorded.
	waitForAuditCount(t, s, 100_000+creates)
}

func measureCreates(t *testing.T, st *storage.Storage, key []byte, perm users.Permissions, n int, prefix string) time.Duration {
	t.Helper()
	signed := signToken(t, perm, key)
	handler := handle(resourcePostHandler(diskcache.NewNoOp()), "", st, &settings.Server{})

	start := time.Now()
	for i := 0; i < n; i++ {
		req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("/%s-%d.txt", prefix, i), strings.NewReader("x"))
		req.Header.Set("X-Auth", signed)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("create %d: expected 200, got %d body=%q", i, rec.Code, rec.Body.String())
		}
	}
	return time.Since(start)
}
