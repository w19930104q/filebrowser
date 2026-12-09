package fbhttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asdine/storm/v3"

	"github.com/filebrowser/filebrowser/v2/audit"
	fbAuth "github.com/filebrowser/filebrowser/v2/auth"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/storage"
	"github.com/filebrowser/filebrowser/v2/storage/bolt"
	"github.com/filebrowser/filebrowser/v2/users"
)

// withAuditStore attaches a real audit store to the test storage.
func withAuditStore(t *testing.T, st *storage.Storage) *audit.Store {
	t.Helper()
	s, err := audit.Open(filepath.Join(t.TempDir(), "audit.db"), 0)
	if err != nil {
		t.Fatalf("failed to open audit store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	st.Audit = s
	return s
}

func waitForAuditCount(t *testing.T, s *audit.Store, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		n, err := s.Count()
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		if n >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d audit records, have %d", want, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func queryAudit(t *testing.T, st *storage.Storage, server *settings.Server, token, query string) *audit.Result {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "/audit?"+query, http.NoBody)
	req.Header.Set("X-Auth", token)
	rec := httptest.NewRecorder()
	handle(auditGetHandler, "", st, server).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%q", rec.Code, rec.Body.String())
	}
	res := &audit.Result{}
	if err := json.Unmarshal(rec.Body.Bytes(), res); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	return res
}

// Administrators see every record; regular users only their own, even if
// they explicitly ask for someone else's.
func TestAuditGetHandlerScoping(t *testing.T) {
	key := []byte("test-signing-key")

	db, err := storm.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	st, err := bolt.NewStorage(db)
	if err != nil {
		t.Fatalf("failed to get storage: %v", err)
	}
	s := withAuditStore(t, st)

	admin := &users.User{Username: "admin", Password: "pw", Perm: users.Permissions{Admin: true}}
	if err := st.Users.Save(admin); err != nil {
		t.Fatalf("failed to save admin: %v", err)
	}
	alice := &users.User{Username: "alice", Password: "pw"}
	if err := st.Users.Save(alice); err != nil {
		t.Fatalf("failed to save alice: %v", err)
	}
	if err := st.Settings.Save(&settings.Settings{Key: key}); err != nil {
		t.Fatalf("failed to save settings: %v", err)
	}

	server := &settings.Server{Root: t.TempDir()}

	s.Log(&audit.Event{Actor: "admin", Action: audit.ActionLogin, IP: "1.1.1.1"})
	s.Log(&audit.Event{Actor: "alice", Action: audit.ActionFileDelete, Path: "/a.txt", IP: "2.2.2.2"})
	waitForAuditCount(t, s, 2)

	adminToken := signShareTestToken(t, admin.ID, "admin", admin.Perm, key)
	res := queryAudit(t, st, server, adminToken, "")
	if res.Total != 2 {
		t.Fatalf("admin should see all 2 records, got %d", res.Total)
	}

	userToken := signShareTestToken(t, alice.ID, "alice", alice.Perm, key)
	res = queryAudit(t, st, server, userToken, "actor=admin")
	if res.Total != 1 || res.Events[0].Actor != "alice" {
		t.Fatalf("regular user must only see own records, got %+v", res.Events)
	}
}

// Login attempts must be audited — success and failure — and the records
// must never contain the password.
func TestLoginHandlerAuditsAndHidesSecrets(t *testing.T) {
	key := []byte("test-signing-key")
	const password = "Sup3rSecretPassword!"

	db, err := storm.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	st, err := bolt.NewStorage(db)
	if err != nil {
		t.Fatalf("failed to get storage: %v", err)
	}
	s := withAuditStore(t, st)

	hashed, err := users.ValidateAndHashPwd(password, 1)
	if err != nil {
		t.Fatalf("failed to hash password: %v", err)
	}
	if err := st.Users.Save(&users.User{Username: "alice", Password: hashed}); err != nil {
		t.Fatalf("failed to save user: %v", err)
	}
	if err := st.Settings.Save(&settings.Settings{
		Key:        key,
		AuthMethod: fbAuth.MethodJSONAuth,
	}); err != nil {
		t.Fatalf("failed to save settings: %v", err)
	}
	if err := st.Auth.Save(&fbAuth.JSONAuth{}); err != nil {
		t.Fatalf("failed to save auther: %v", err)
	}

	server := &settings.Server{Root: t.TempDir()}
	login := func(body string) *httptest.ResponseRecorder {
		req, _ := http.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handle(loginHandler(time.Hour), "", st, server).ServeHTTP(rec, req)
		return rec
	}

	if rec := login(`{"username":"alice","password":"` + password + `"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid login: expected 200, got %d", rec.Code)
	}
	if rec := login(`{"username":"alice","password":"wrong-password"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("invalid login: expected 403, got %d", rec.Code)
	}

	waitForAuditCount(t, s, 2)
	res, err := s.Query(audit.Filter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if res.Total != 2 {
		t.Fatalf("expected 2 audit records, got %d", res.Total)
	}

	var sawLogin, sawFailed bool
	for _, ev := range res.Events {
		if ev.Actor != "alice" {
			t.Fatalf("expected actor alice, got %q", ev.Actor)
		}
		switch ev.Action {
		case audit.ActionLogin:
			sawLogin = true
		case audit.ActionLoginFailed:
			sawFailed = true
		default:
			t.Fatalf("unexpected action %q", ev.Action)
		}
		encoded, _ := json.Marshal(ev)
		if strings.Contains(string(encoded), password) || strings.Contains(string(encoded), "wrong-password") {
			t.Fatalf("audit record leaks credentials: %s", encoded)
		}
	}
	if !sawLogin || !sawFailed {
		t.Fatalf("expected login and login_failed records, got %+v", res.Events)
	}
}
