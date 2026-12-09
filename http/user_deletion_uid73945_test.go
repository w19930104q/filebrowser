package fbhttp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/asdine/storm/v3"
	"testing/fstest"

	"github.com/filebrowser/filebrowser/v2/diskcache"
	fberrors "github.com/filebrowser/filebrowser/v2/errors"
	"github.com/filebrowser/filebrowser/v2/img"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/share"
	"github.com/filebrowser/filebrowser/v2/storage"
	"github.com/filebrowser/filebrowser/v2/storage/bolt"
	"github.com/filebrowser/filebrowser/v2/users"
)

type uid73945DeletionFixture struct {
	t           *testing.T
	root        string
	st          *storage.Storage
	srv         *httptest.Server
	cache       *memoryUploadCache
	admin       *users.User
	victim      *users.User
	key         []byte
	adminToken  string
	victimToken string
}

func newUID73945DeletionFixture(t *testing.T) *uid73945DeletionFixture {
	t.Helper()

	root := t.TempDir()
	victimScope := filepath.Join(root, "victim")
	if err := os.MkdirAll(victimScope, 0o755); err != nil {
		t.Fatalf("create victim scope: %v", err)
	}

	db, err := storm.Open(filepath.Join(t.TempDir(), "filebrowser.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	st, err := bolt.NewStorage(db)
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}

	key := []byte("user-deletion-test-key-0123456789")
	if err := st.Settings.Save(&settings.Settings{Key: key}); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	admin := &users.User{
		Username: "admin",
		Password: "admin-password",
		Scope:    "/",
		Perm: users.Permissions{
			Admin:    true,
			Download: true,
			Delete:   true,
			Create:   true,
			Modify:   true,
			Share:    true,
		},
	}
	if err := st.Users.Save(admin); err != nil {
		t.Fatalf("save admin: %v", err)
	}

	victim := &users.User{
		Username: "victim",
		Password: "victim-password",
		Scope:    "/victim",
		Perm: users.Permissions{
			Create:   true,
			Modify:   true,
			Download: true,
			Delete:   true,
			Share:    true,
		},
	}
	if err := st.Users.Save(victim); err != nil {
		t.Fatalf("save victim: %v", err)
	}

	cache := newMemoryUploadCache()
	t.Cleanup(cache.Close)

	handler, err := NewHandler(
		img.New(1),
		diskcache.NewNoOp(),
		cache,
		st,
		&settings.Server{Root: root},
		fstest.MapFS{},
	)
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &uid73945DeletionFixture{
		t:           t,
		root:        root,
		st:          st,
		srv:         srv,
		cache:       cache,
		admin:       admin,
		victim:      victim,
		key:         key,
		adminToken:  signShareTestToken(t, admin.ID, admin.Username, admin.Perm, key),
		victimToken: signShareTestToken(t, victim.ID, victim.Username, victim.Perm, key),
	}
}

func (f *uid73945DeletionFixture) request(method, path, token string, body io.Reader, headers ...map[string]string) *http.Response {
	f.t.Helper()

	if body == nil {
		body = http.NoBody
	}
	req, err := http.NewRequest(method, f.srv.URL+path, body)
	if err != nil {
		f.t.Fatalf("build request %s %s: %v", method, path, err)
	}
	if token != "" {
		req.Header.Set("X-Auth", token)
	}
	for _, header := range headers {
		for key, value := range header {
			req.Header.Set(key, value)
		}
	}

	res, err := f.srv.Client().Do(req)
	if err != nil {
		f.t.Fatalf("request %s %s: %v", method, path, err)
	}
	return res
}

func (f *uid73945DeletionFixture) deleteVictim() {
	f.t.Helper()

	res := f.request(
		http.MethodDelete,
		"/api/users/"+strconv.FormatUint(uint64(f.victim.ID), 10),
		f.adminToken,
		bytes.NewReader([]byte(`{}`)),
		map[string]string{"Content-Type": "application/json"},
	)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("delete victim: status %d body %q", res.StatusCode, string(body))
	}
}

func (f *uid73945DeletionFixture) createTUSUpload(name string, length int64) {
	f.t.Helper()

	res := f.request(
		http.MethodPost,
		"/api/tus/"+name,
		f.victimToken,
		nil,
		map[string]string{"Upload-Length": strconv.FormatInt(length, 10)},
	)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusCreated {
		f.t.Fatalf("create TUS %s: status %d body %q", name, res.StatusCode, string(body))
	}
}

func (f *uid73945DeletionFixture) patchTUS(name string, offset int64, chunk []byte) *http.Response {
	f.t.Helper()
	return f.request(
		http.MethodPatch,
		"/api/tus/"+name,
		f.victimToken,
		bytes.NewReader(chunk),
		map[string]string{
			"Content-Type":  "application/offset+octet-stream",
			"Upload-Offset": strconv.FormatInt(offset, 10),
		},
	)
}

func TestUID73945DeletionCascadesSharesUploadsAndTokens(t *testing.T) {
	t.Parallel()

	f := newUID73945DeletionFixture(t)
	keepPath := filepath.Join(f.root, "victim", "keep.txt")
	if err := os.WriteFile(keepPath, []byte("keep-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	adminDeletePath := filepath.Join(f.root, "victim", "admin-delete.txt")
	if err := os.WriteFile(adminDeletePath, []byte("can-be-deleted-by-admin"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := f.st.Share.Save(&share.Link{
		Hash:   "old-share-hash",
		Path:   "/keep.txt",
		UserID: f.victim.ID,
	}); err != nil {
		t.Fatalf("save old share: %v", err)
	}

	partialRealPath := filepath.Join(f.root, "victim", "partial.bin")
	emptyRealPath := filepath.Join(f.root, "victim", "empty.bin")
	f.createTUSUpload("partial.bin", 100)
	patchRes := f.patchTUS("partial.bin", 0, []byte("0123456789"))
	patchBody, _ := io.ReadAll(patchRes.Body)
	patchRes.Body.Close()
	if patchRes.StatusCode != http.StatusNoContent {
		t.Fatalf("partial PATCH: status %d body %q", patchRes.StatusCode, string(patchBody))
	}

	f.createTUSUpload("empty.bin", 10)
	if size, err := os.Stat(partialRealPath); err != nil || size.Size() != 10 {
		t.Fatalf("partial file before deletion: stat=%+v err=%v", size, err)
	}
	if _, err := f.cache.GetLength(partialRealPath); err != nil {
		t.Fatalf("partial upload not tracked: %v", err)
	}
	if _, err := f.cache.GetLength(emptyRealPath); err != nil {
		t.Fatalf("empty upload not tracked: %v", err)
	}

	f.deleteVictim()

	// All persisted shares are gone and the public route reports not found.
	if _, err := f.st.Share.GetByHash("old-share-hash"); !errors.Is(err, fberrors.ErrNotExist) {
		t.Fatalf("old share still stored: err=%v", err)
	}
	publicRes := f.request(http.MethodGet, "/api/public/dl/old-share-hash/keep.txt", "", nil)
	publicBody, _ := io.ReadAll(publicRes.Body)
	publicRes.Body.Close()
	if publicRes.StatusCode != http.StatusNotFound {
		t.Fatalf("old public share: status %d body %q, want 404", publicRes.StatusCode, string(publicBody))
	}

	// The deleted user's JWT is rejected on the next authenticated request.
	oldTokenRes := f.request(http.MethodGet, "/api/users", f.victimToken, nil)
	oldTokenBody, _ := io.ReadAll(oldTokenRes.Body)
	oldTokenRes.Body.Close()
	if oldTokenRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old victim token: status %d body %q, want 401", oldTokenRes.StatusCode, string(oldTokenBody))
	}

	// Unfinished sessions and their bytes are removed.
	for _, path := range []string{partialRealPath, emptyRealPath} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("partial file %s still exists: stat err=%v", path, err)
		}
	}
	if _, err := f.cache.GetLength(partialRealPath); err == nil {
		t.Fatal("partial upload cache entry survived deletion")
	}
	if _, err := f.cache.GetLength(emptyRealPath); err == nil {
		t.Fatal("empty upload cache entry survived deletion")
	}

	// The account's regular files remain in place.
	keepBytes, err := os.ReadFile(keepPath)
	if err != nil {
		t.Fatalf("retained user file missing: %v", err)
	}
	if string(keepBytes) != "keep-content" {
		t.Fatalf("retained content = %q", string(keepBytes))
	}

	// The administrator can still read and explicitly delete those files.
	rawRes := f.request(http.MethodGet, "/api/raw/victim/keep.txt", f.adminToken, nil)
	rawBody, _ := io.ReadAll(rawRes.Body)
	rawRes.Body.Close()
	if rawRes.StatusCode != http.StatusOK || string(rawBody) != "keep-content" {
		t.Fatalf("admin raw read: status=%d body=%q", rawRes.StatusCode, string(rawBody))
	}
	deleteFileRes := f.request(http.MethodDelete, "/api/resources/victim/admin-delete.txt", f.adminToken, nil)
	deleteFileBody, _ := io.ReadAll(deleteFileRes.Body)
	deleteFileRes.Body.Close()
	if deleteFileRes.StatusCode != http.StatusNoContent {
		t.Fatalf("admin delete retained file: status=%d body=%q", deleteFileRes.StatusCode, string(deleteFileBody))
	}
	if _, err := os.Stat(adminDeletePath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("admin-deleted file still exists: err=%v", err)
	}

	// Recreating the same username gets a new ID and no old share/session.
	recreated := &users.User{
		Username: "victim",
		Password: "new-victim-password",
		Scope:    "/victim",
		Perm:     f.victim.Perm,
	}
	if err := f.st.Users.Save(recreated); err != nil {
		t.Fatalf("recreate victim: %v", err)
	}
	if recreated.ID == f.victim.ID {
		t.Fatalf("recreated user reused old ID %d", recreated.ID)
	}
	if err := f.st.Share.Save(&share.Link{
		Hash:   "new-share-hash",
		Path:   "/keep.txt",
		UserID: recreated.ID,
	}); err != nil {
		t.Fatalf("save new share: %v", err)
	}
	newToken := signShareTestToken(t, recreated.ID, recreated.Username, recreated.Perm, f.key)

	oldIDTokenRes := f.request(
		http.MethodGet,
		"/api/users/"+strconv.FormatUint(uint64(f.victim.ID), 10),
		f.victimToken,
		nil,
	)
	oldIDTokenRes.Body.Close()
	if oldIDTokenRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token after recreate: status %d, want 401", oldIDTokenRes.StatusCode)
	}

	newUserRes := f.request(
		http.MethodGet,
		"/api/users/"+strconv.FormatUint(uint64(recreated.ID), 10),
		newToken,
		nil,
	)
	newUserBody, _ := io.ReadAll(newUserRes.Body)
	newUserRes.Body.Close()
	if newUserRes.StatusCode != http.StatusOK {
		t.Fatalf("new account token: status %d body %q", newUserRes.StatusCode, string(newUserBody))
	}

	oldShareRes := f.request(http.MethodGet, "/api/public/dl/old-share-hash/keep.txt", "", nil)
	oldShareRes.Body.Close()
	if oldShareRes.StatusCode != http.StatusNotFound {
		t.Fatalf("old share after recreate: status %d, want 404", oldShareRes.StatusCode)
	}

	newShareRes := f.request(http.MethodGet, "/api/public/dl/new-share-hash/keep.txt", "", nil)
	newShareBody, _ := io.ReadAll(newShareRes.Body)
	newShareRes.Body.Close()
	if newShareRes.StatusCode != http.StatusOK || string(newShareBody) != "keep-content" {
		t.Fatalf("new share: status=%d body=%q", newShareRes.StatusCode, string(newShareBody))
	}
}

func TestUID73945Delete50000FilesUnderFiveSeconds(t *testing.T) {
	root := t.TempDir()
	scope := filepath.Join(root, "many-files-user")
	if err := os.MkdirAll(scope, 0o755); err != nil {
		t.Fatal(err)
	}

	const fileCount = 50000
	for i := 0; i < fileCount; i++ {
		name := filepath.Join(scope, "file-"+strconv.Itoa(i)+".txt")
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatalf("create file %d: %v", i, err)
		}
	}

	db, err := storm.Open(filepath.Join(t.TempDir(), "filebrowser.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	st, err := bolt.NewStorage(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Settings.Save(&settings.Settings{Key: []byte("performance-test-key")}); err != nil {
		t.Fatal(err)
	}
	user := &users.User{Username: "many", Password: "pw", Scope: "/many-files-user"}
	if err := st.Users.Save(user); err != nil {
		t.Fatal(err)
	}

	cache := newMemoryUploadCache()
	t.Cleanup(cache.Close)

	start := time.Now()
	if err := st.DeleteUser(context.Background(), root, false, user.ID, cache); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatalf("delete 50k-file user took %s, want under 5s", elapsed)
	}
	t.Logf("deleted user with %d files in %s", fileCount, elapsed)

	entries, err := os.ReadDir(scope)
	if err != nil {
		t.Fatalf("read retained scope: %v", err)
	}
	if len(entries) != fileCount {
		t.Fatalf("retained file count = %d, want %d", len(entries), fileCount)
	}
	if _, err := st.Users.Get("", false, user.ID); !errors.Is(err, fberrors.ErrNotExist) {
		t.Fatalf("deleted user lookup err=%v, want ErrNotExist", err)
	}
}

type uid73945SlowReader struct {
	first      []byte
	started    chan struct{}
	release    chan struct{}
	releaseOne sync.Once
	startOne   sync.Once
}

func (r *uid73945SlowReader) Read(p []byte) (int, error) {
	r.startOne.Do(func() { close(r.started) })

	if len(r.first) > 0 {
		n := copy(p, r.first)
		r.first = r.first[n:]
		return n, nil
	}

	<-r.release
	return 0, io.EOF
}

func (r *uid73945SlowReader) Release() {
	r.releaseOne.Do(func() { close(r.release) })
}

func TestUID73945TerminatesInFlightUpload(t *testing.T) {
	t.Parallel()

	f := newUID73945DeletionFixture(t)
	slowPath := filepath.Join(f.root, "victim", "slow.bin")
	f.createTUSUpload("slow.bin", 1024)

	reader := &uid73945SlowReader{
		first:   []byte("abcde"),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	t.Cleanup(reader.Release)

	req, err := http.NewRequest(http.MethodPatch, f.srv.URL+"/api/tus/slow.bin", reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Auth", f.victimToken)
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Upload-Offset", "0")

	patchDone := make(chan *http.Response, 1)
	patchErr := make(chan error, 1)
	go func() {
		res, err := f.srv.Client().Do(req)
		if err != nil {
			patchErr <- err
			return
		}
		patchDone <- res
	}()

	select {
	case <-reader.started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow upload body was not read")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		gate := f.cache.gates.gateFor(f.victim.ID)
		gate.mu.Lock()
		active := len(gate.active)
		gate.mu.Unlock()
		if active == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Wait until the first chunk has actually reached the disk file.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if info, statErr := os.Stat(slowPath); statErr == nil && info.Size() == 5 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	f.deleteVictim()

	if _, err := os.Stat(slowPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("in-flight partial survived deletion: stat err=%v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(slowPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("partial file reappeared after deletion; writes may still be active")
	}

	reader.Release()
	select {
	case res := <-patchDone:
		_ = res.Body.Close()
	case err := <-patchErr:
		t.Logf("in-flight PATCH ended with transport error after termination: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("terminated PATCH did not finish")
	}

	if _, err := os.Stat(slowPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("partial file exists after PATCH ended: %v", err)
	}
}
