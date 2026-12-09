package fbhttp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/asdine/storm/v3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/filebrowser/filebrowser/v2/diskcache"
	"github.com/filebrowser/filebrowser/v2/img"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/storage"
	"github.com/filebrowser/filebrowser/v2/storage/bolt"
	"github.com/filebrowser/filebrowser/v2/users"
)

const quotaTestKey = "test-signing-key"

func newQuotaFeatureStorage(t *testing.T, scope string, limit *int64, admin bool) *storage.Storage {
	t.Helper()

	db, err := storm.Open(filepath.Join(t.TempDir(), "filebrowser.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	st, err := bolt.NewStorage(db)
	require.NoError(t, err)

	perm := users.Permissions{
		Admin:    admin,
		Create:   true,
		Modify:   true,
		Rename:   true,
		Delete:   true,
		Download: true,
	}
	require.NoError(t, st.Users.Save(&users.User{
		Username:     "quota-user",
		Password:     "pw",
		Perm:         perm,
		StorageLimit: limit,
	}))
	require.NoError(t, st.Settings.Save(&settings.Settings{Key: []byte(quotaTestKey)}))

	st.Users = &customFSUser{
		Store: st.Users,
		fs:    afero.NewBasePathFs(afero.NewOsFs(), scope),
	}

	return st
}

func setQuotaFeatureLimit(t *testing.T, st *storage.Storage, limit int64) {
	t.Helper()

	customStore, ok := st.Users.(*customFSUser)
	require.True(t, ok)

	u, err := customStore.Store.Get("", false, uint(1))
	require.NoError(t, err)
	u.StorageLimit = &limit
	require.NoError(t, customStore.Store.Update(u))
}

func quotaFeatureToken(t *testing.T, perm users.Permissions) string {
	t.Helper()
	return signToken(t, perm, []byte(quotaTestKey))
}

func serveQuotaFeatureRequest(t *testing.T, h http.Handler, method, target, token string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(method, target, body)
	req.Header.Set("X-Auth", token)
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func quotaFeatureDirBytes(t *testing.T, dir string) int64 {
	t.Helper()

	var total int64
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	}))
	return total
}

func assertNoQuotaFeatureTempFiles(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if strings.Contains(name, ".upload-") || strings.Contains(name, ".quota-copy-") {
			t.Fatalf("temporary upload/copy file was left behind: %s", name)
		}
	}
}

func TestResourceQuotaExactBoundaryAndOverwrite(t *testing.T) {
	scope := t.TempDir()
	limit := int64(10)
	st := newQuotaFeatureStorage(t, scope, &limit, false)
	perm := users.Permissions{Create: true, Modify: true}
	token := quotaFeatureToken(t, perm)
	h := handle(resourcePostHandler(diskcache.NewNoOp()), "", st, &settings.Server{})

	// Used zero + new size exactly equal to the cap must be accepted.
	rec := serveQuotaFeatureRequest(t, h, http.MethodPost, "/exact.txt", token, strings.NewReader(strings.Repeat("A", 10)), nil)
	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	data, err := os.ReadFile(filepath.Join(scope, "exact.txt"))
	require.NoError(t, err)
	require.Len(t, data, 10)
	require.NoError(t, os.Remove(filepath.Join(scope, "exact.txt")))

	// One byte over the cap must fail before a final or temporary file remains.
	rec = serveQuotaFeatureRequest(t, h, http.MethodPost, "/over.txt", token, strings.NewReader(strings.Repeat("B", 11)), nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body=%s", rec.Body.String())
	_, err = os.Stat(filepath.Join(scope, "over.txt"))
	require.True(t, os.IsNotExist(err))
	assertNoQuotaFeatureTempFiles(t, scope)

	// Overwriting a six-byte file with ten bytes is recalculated as the new
	// ten-byte footprint, not old six plus new ten.
	require.NoError(t, os.WriteFile(filepath.Join(scope, "old.txt"), []byte("old-dd"), 0o644))
	rec = serveQuotaFeatureRequest(t, h, http.MethodPost, "/old.txt?override=true", token, strings.NewReader(strings.Repeat("C", 10)), nil)
	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	data, err = os.ReadFile(filepath.Join(scope, "old.txt"))
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("C", 10), string(data))

	// The old destination is now ten bytes. An eleven-byte replacement projects
	// to eleven and must be rejected while preserving the previous complete file.
	rec = serveQuotaFeatureRequest(t, h, http.MethodPost, "/old.txt?override=true", token, strings.NewReader(strings.Repeat("D", 11)), nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body=%s", rec.Body.String())
	data, err = os.ReadFile(filepath.Join(scope, "old.txt"))
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("C", 10), string(data))
	assertNoQuotaFeatureTempFiles(t, scope)
}

func TestResourceQuotaConcurrentUploadsOneSucceeds(t *testing.T) {
	scope := t.TempDir()
	limit := int64(10)
	st := newQuotaFeatureStorage(t, scope, &limit, false)
	perm := users.Permissions{Create: true, Modify: true}
	token := quotaFeatureToken(t, perm)
	h := handle(resourcePostHandler(diskcache.NewNoOp()), "", st, &settings.Server{})

	const uploadSize = 6
	barrier := make(chan struct{})
	codes := make(chan int, 2)
	var wg sync.WaitGroup

	for _, name := range []string{"a.txt", "b.txt"} {
		name := name
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			rec := serveQuotaFeatureRequest(t, h, http.MethodPost, "/"+name, token,
				strings.NewReader(strings.Repeat("X", uploadSize)), nil)
			codes <- rec.Code
		}()
	}

	close(barrier)
	wg.Wait()
	close(codes)

	var successes, quotaFailures, otherFailures int
	for code := range codes {
		switch code {
		case http.StatusOK:
			successes++
		case http.StatusRequestEntityTooLarge:
			quotaFailures++
		default:
			otherFailures++
		}
	}
	require.Equal(t, 1, successes)
	require.Equal(t, 1, quotaFailures)
	require.Zero(t, otherFailures)

	finalUsage := quotaFeatureDirBytes(t, scope)
	require.LessOrEqual(t, finalUsage, limit)
	require.Equal(t, int64(uploadSize), finalUsage)
	assertNoQuotaFeatureTempFiles(t, scope)

	present := 0
	for _, name := range []string{"a.txt", "b.txt"} {
		info, err := os.Stat(filepath.Join(scope, name))
		if err == nil {
			require.Equal(t, int64(uploadSize), info.Size())
			present++
		} else {
			require.True(t, os.IsNotExist(err))
		}
	}
	require.Equal(t, 1, present)
}

func TestTusQuotaRejectionAllowsResumedRemainingQuota(t *testing.T) {
	scope := t.TempDir()
	limit := int64(10)
	st := newQuotaFeatureStorage(t, scope, &limit, false)
	perm := users.Permissions{Create: true, Modify: true}
	token := quotaFeatureToken(t, perm)
	cache := newMemoryUploadCache()
	t.Cleanup(cache.Close)
	post := handle(tusPostHandler(cache), "", st, &settings.Server{})
	patch := handle(tusPatchHandler(cache), "", st, &settings.Server{})

	// A creation request whose declared total exceeds the cap is rejected
	// before the destination is created.
	rec := serveQuotaFeatureRequest(t, post, http.MethodPost, "/too-big.bin", token, nil,
		map[string]string{"Upload-Length": "11"})
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body=%s", rec.Body.String())
	_, err := os.Stat(filepath.Join(scope, "too-big.bin"))
	require.True(t, os.IsNotExist(err))

	rec = serveQuotaFeatureRequest(t, post, http.MethodPost, "/resume.bin", token, nil,
		map[string]string{"Upload-Length": "10"})
	require.Equal(t, http.StatusCreated, rec.Code, "body=%s", rec.Body.String())

	firstChunk := bytes.Repeat([]byte("A"), 6)
	rec = serveQuotaFeatureRequest(t, patch, http.MethodPatch, "/resume.bin", token, bytes.NewReader(firstChunk),
		map[string]string{
			"Content-Type":  "application/offset+octet-stream",
			"Upload-Offset": "0",
		})
	require.Equal(t, http.StatusNoContent, rec.Code, "body=%s", rec.Body.String())
	require.Equal(t, "6", rec.Header().Get("Upload-Offset"))

	// Lower the cap below the six committed bytes plus the four-byte tail.
	setQuotaFeatureLimit(t, st, 9)
	rec = serveQuotaFeatureRequest(t, patch, http.MethodPatch, "/resume.bin", token,
		bytes.NewReader(bytes.Repeat([]byte("B"), 4)),
		map[string]string{
			"Content-Type":  "application/offset+octet-stream",
			"Upload-Offset": "6",
		})
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body=%s", rec.Body.String())

	info, err := os.Stat(filepath.Join(scope, "resume.bin"))
	require.NoError(t, err)
	require.Equal(t, int64(6), info.Size())

	// Raising the cap and resuming at the acknowledged offset must use the
	// remaining four bytes rather than restarting or bypassing the cap.
	setQuotaFeatureLimit(t, st, 10)
	rec = serveQuotaFeatureRequest(t, patch, http.MethodPatch, "/resume.bin", token,
		bytes.NewReader(bytes.Repeat([]byte("B"), 4)),
		map[string]string{
			"Content-Type":  "application/offset+octet-stream",
			"Upload-Offset": "6",
		})
	require.Equal(t, http.StatusNoContent, rec.Code, "body=%s", rec.Body.String())

	data, err := os.ReadFile(filepath.Join(scope, "resume.bin"))
	require.NoError(t, err)
	require.Len(t, data, 10)
	require.Equal(t, bytes.Repeat([]byte("A"), 6), data[:6])
	require.Equal(t, bytes.Repeat([]byte("B"), 4), data[6:])
}

func TestResourceCopyMoveAndOverwriteQuota(t *testing.T) {
	scope := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(scope, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(scope, "src", "a.txt"), []byte("abcdef"), 0o644))

	limit := int64(10)
	st := newQuotaFeatureStorage(t, scope, &limit, false)
	perm := users.Permissions{Create: true, Modify: true, Rename: true}
	token := quotaFeatureToken(t, perm)
	h := handle(resourcePatchHandler(diskcache.NewNoOp()), "", st, &settings.Server{})

	// Existing source occupies six bytes. Copying it adds six more, so a ten
	// byte cap rejects the recursive copy before the destination tree exists.
	target := "/src?action=copy&destination=/copy-new"
	rec := serveQuotaFeatureRequest(t, h, http.MethodPatch, target, token, nil, nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body=%s", rec.Body.String())
	_, err := os.Stat(filepath.Join(scope, "copy-new"))
	require.True(t, os.IsNotExist(err))

	setQuotaFeatureLimit(t, st, 12)
	rec = serveQuotaFeatureRequest(t, h, http.MethodPatch, target, token, nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	data, err := os.ReadFile(filepath.Join(scope, "copy-new", "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "abcdef", string(data))

	// Moving within the same account does not add the source bytes; the final
	// footprint is the existing six-byte source plus six-byte copy.
	rec = serveQuotaFeatureRequest(t, h, http.MethodPatch, "/src?action=rename&destination=/moved", token, nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	data, err = os.ReadFile(filepath.Join(scope, "moved", "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "abcdef", string(data))
	_, err = os.Stat(filepath.Join(scope, "src"))
	require.True(t, os.IsNotExist(err))

	// Overwriting a larger destination with a smaller copied file uses the new
	// file size in the final projection.
	overScope := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(overScope, "src2"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(overScope, "overdst"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(overScope, "src2", "a.txt"), []byte("abcdef"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(overScope, "overdst", "a.txt"), bytes.Repeat([]byte("Z"), 10), 0o644))

	overSt := newQuotaFeatureStorage(t, overScope, quotaFeaturePtrInt64(12), false)
	overToken := quotaFeatureToken(t, perm)
	overH := handle(resourcePatchHandler(diskcache.NewNoOp()), "", overSt, &settings.Server{})
	rec = serveQuotaFeatureRequest(t, overH, http.MethodPatch,
		"/src2?action=copy&destination=/overdst&override=true", overToken, nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())
	data, err = os.ReadFile(filepath.Join(overScope, "overdst", "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "abcdef", string(data))
	require.Equal(t, int64(12), quotaFeatureDirBytes(t, overScope))
}

func TestUserQuotaAdminAPI(t *testing.T) {
	scope := t.TempDir()
	st := newQuotaFeatureStorage(t, scope, nil, true)
	perm := users.Permissions{Admin: true}
	token := quotaFeatureToken(t, perm)
	cache := newMemoryUploadCache()
	t.Cleanup(cache.Close)
	assets := fstest.MapFS{"public/index.html": &fstest.MapFile{Data: []byte("<html></html>")}}

	h, err := NewHandler(img.New(1), diskcache.NewNoOp(), cache, st, &settings.Server{Root: scope}, assets)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(scope, "data.txt"), []byte("abc"), 0o644))

	rec := serveQuotaFeatureRequest(t, h, http.MethodGet, "/api/users/1/usage", token, nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var usage UserUsageResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &usage))
	require.Equal(t, uint(1), usage.ID)
	require.Equal(t, int64(3), usage.Used)
	require.False(t, usage.Limited)
	require.Nil(t, usage.Limit)

	updateBody := strings.NewReader(`{"what":"user","which":["storageLimit"],"data":{"id":1,"storageLimit":10}}`)
	rec = serveQuotaFeatureRequest(t, h, http.MethodPut, "/api/users/1", token, updateBody,
		map[string]string{"Content-Type": "application/json"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = serveQuotaFeatureRequest(t, h, http.MethodGet, "/api/users/1/usage", token, nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &usage))
	require.True(t, usage.Limited)
	require.NotNil(t, usage.Limit)
	require.Equal(t, int64(10), *usage.Limit)
	require.NotNil(t, usage.Remaining)
	require.Equal(t, int64(7), *usage.Remaining)

	rec = serveQuotaFeatureRequest(t, h, http.MethodGet, "/api/users", token, nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var listed []struct {
		ID           uint   `json:"id"`
		StorageUsed  int64  `json:"storageUsed"`
		StorageLimit *int64 `json:"storageLimit"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed, 1)
	require.Equal(t, int64(3), listed[0].StorageUsed)
	require.NotNil(t, listed[0].StorageLimit)
	require.Equal(t, int64(10), *listed[0].StorageLimit)
}

func TestResourceQuotaAtomicOverwriteReplacesSymlinkEntry(t *testing.T) {
	scope := t.TempDir()
	limit := int64(10)
	st := newQuotaFeatureStorage(t, scope, &limit, false)
	perm := users.Permissions{Create: true, Modify: true}
	token := quotaFeatureToken(t, perm)
	h := handle(resourcePostHandler(diskcache.NewNoOp()), "", st, &settings.Server{})

	// target.txt is a real ten-byte file and link.txt is an in-scope symlink
	// to it. Replacing the symlink itself with a new ten-byte file leaves the
	// target in place, so the final account usage is twenty bytes.
	require.NoError(t, os.WriteFile(filepath.Join(scope, "target.txt"), bytes.Repeat([]byte("T"), 10), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(scope, "target.txt"), filepath.Join(scope, "link.txt")))

	rec := serveQuotaFeatureRequest(t, h, http.MethodPost, "/link.txt?override=true", token,
		strings.NewReader(strings.Repeat("N", 10)), nil)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body=%s", rec.Body.String())

	target, err := os.ReadFile(filepath.Join(scope, "target.txt"))
	require.NoError(t, err)
	require.Equal(t, bytes.Repeat([]byte("T"), 10), target)

	linkInfo, err := os.Lstat(filepath.Join(scope, "link.txt"))
	require.NoError(t, err)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	assertNoQuotaFeatureTempFiles(t, scope)
}

func quotaFeaturePtrInt64(value int64) *int64 {
	return &value
}
