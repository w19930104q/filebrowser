package fbhttp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/asdine/storm/v3"
	"github.com/golang-jwt/jwt/v5"

	fbAuth "github.com/filebrowser/filebrowser/v2/auth"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/storage"
	"github.com/filebrowser/filebrowser/v2/storage/bolt"
	"github.com/filebrowser/filebrowser/v2/users"
)

type sessionRevocationEnv struct {
	t       *testing.T
	dir     string
	dbPath  string
	db      *storm.DB
	st      *storage.Storage
	h       http.Handler
	key     []byte
	adminID uint
	userID  uint
}

func newSessionRevocationEnv(t *testing.T) *sessionRevocationEnv {
	t.Helper()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "filebrowser.db")
	db, err := storm.Open(dbPath)
	if err != nil {
		t.Fatalf("open storm db: %v", err)
	}

	st, err := bolt.NewStorage(db)
	if err != nil {
		t.Fatalf("new bolt storage: %v", err)
	}

	key := []byte("session-revocation-test-key")
	if err := st.Settings.Save(&settings.Settings{
		Key:                   key,
		AuthMethod:            fbAuth.MethodJSONAuth,
		MinimumPasswordLength: 1,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if err := st.Auth.Save(&fbAuth.JSONAuth{}); err != nil {
		t.Fatalf("save json auther: %v", err)
	}

	adminPassword, err := users.HashPwd("SessionAdminPass!2026")
	if err != nil {
		t.Fatal(err)
	}
	admin := &users.User{
		Username: "session-admin",
		Password: adminPassword,
		Perm:     users.Permissions{Admin: true},
	}
	if err := st.Users.Save(admin); err != nil {
		t.Fatalf("save admin: %v", err)
	}

	userPassword, err := users.HashPwd("SessionUserOld!2026")
	if err != nil {
		t.Fatal(err)
	}
	user := &users.User{
		Username: "session-user",
		Password: userPassword,
		Perm:     users.Permissions{Download: true},
	}
	if err := st.Users.Save(user); err != nil {
		t.Fatalf("save user: %v", err)
	}

	env := &sessionRevocationEnv{
		t:       t,
		dir:     dir,
		dbPath:  dbPath,
		db:      db,
		st:      st,
		key:     key,
		adminID: admin.ID,
		userID:  user.ID,
	}
	env.h = env.newHandler(st)
	t.Cleanup(func() { _ = env.db.Close() })
	return env
}

func (e *sessionRevocationEnv) newHandler(st *storage.Storage) http.Handler {
	e.t.Helper()

	h, err := NewHandler(
		nil,
		nil,
		nil,
		st,
		&settings.Server{Root: e.dir},
		fstest.MapFS{},
	)
	if err != nil {
		e.t.Fatalf("new handler: %v", err)
	}
	return h
}

func (e *sessionRevocationEnv) restart() *storage.Storage {
	e.t.Helper()

	if err := e.db.Close(); err != nil {
		e.t.Fatalf("close db before restart: %v", err)
	}
	db, err := storm.Open(e.dbPath)
	if err != nil {
		e.t.Fatalf("reopen storm db: %v", err)
	}
	st, err := bolt.NewStorage(db)
	if err != nil {
		e.t.Fatalf("reopen storage: %v", err)
	}

	e.db = db
	e.st = st
	e.h = e.newHandler(st)
	return st
}

func (e *sessionRevocationEnv) user(id uint) *users.User {
	e.t.Helper()
	u, err := e.st.Users.Get(e.dir, false, id)
	if err != nil {
		e.t.Fatalf("get user %d: %v", id, err)
	}
	return u
}

func (e *sessionRevocationEnv) token(u *users.User, issuedAgo time.Duration) string {
	e.t.Helper()

	claims := &authToken{
		User: userInfo{
			ID:       u.ID,
			Username: u.Username,
			Perm:     u.Perm,
		},
		SessionVersion: u.SessionVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-issuedAgo)),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(e.key)
	if err != nil {
		e.t.Fatalf("sign token: %v", err)
	}
	return signed
}

func (e *sessionRevocationEnv) request(method, path, token string, body any) *httptest.ResponseRecorder {
	e.t.Helper()

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal request: %v", err)
		}
		reader = bytes.NewReader(payload)
	}

	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("X-Auth", token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func assertSessionRevocationStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%q", rec.Code, want, rec.Body.String())
	}
}

func TestPasswordChangeRevokesAllPriorSessionsAfterRestart(t *testing.T) {
	env := newSessionRevocationEnv(t)
	admin := env.user(env.adminID)
	victim := env.user(env.userID)

	adminToken := env.token(admin, 0)
	firstSession := env.token(victim, time.Minute)
	secondSession := env.token(victim, 2*time.Minute)

	for _, token := range []string{firstSession, secondSession} {
		rec := env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), token, nil)
		assertSessionRevocationStatus(t, rec, http.StatusOK)
	}

	change := map[string]any{
		"what":             "user",
		"which":            []string{"all"},
		"current_password": "SessionAdminPass!2026",
		"data": map[string]any{
			"id":       env.userID,
			"username": "session-user",
			"password": "SessionUserNew!2026",
		},
	}
	rec := env.request(http.MethodPut, fmt.Sprintf("/api/users/%d", env.userID), adminToken, change)
	assertSessionRevocationStatus(t, rec, http.StatusOK)

	for name, token := range map[string]string{
		"first old session":  firstSession,
		"second old session": secondSession,
	} {
		rec := env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), token, nil)
		assertSessionRevocationStatus(t, rec, http.StatusUnauthorized)
		if body := rec.Body.String(); !strings.Contains(body, "Unauthorized") {
			t.Fatalf("%s: expected unauthorized response body, got %q", name, body)
		}
	}

	// The administrator's own modifying session belongs to another account and
	// must remain usable.
	assertSessionRevocationStatus(t, env.request(http.MethodGet, "/api/users", adminToken, nil), http.StatusOK)

	updated := env.user(env.userID)
	if updated.SessionVersion != 1 {
		t.Fatalf("SessionVersion = %d, want 1", updated.SessionVersion)
	}
	if updated.SurvivingSessionTokenHash != "" {
		t.Fatalf("admin password change must not record a survivor for the target user")
	}

	newSession := env.token(updated, 0)
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), newSession, nil), http.StatusOK)

	env.restart()
	for _, token := range []string{firstSession, secondSession} {
		assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), token, nil), http.StatusUnauthorized)
	}

	reopenedUser := env.user(env.userID)
	restartedNewSession := env.token(reopenedUser, 0)
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), restartedNewSession, nil), http.StatusOK)
}

func TestAdminForceLogoutRevokesEverySessionAndSurvivesRestart(t *testing.T) {
	env := newSessionRevocationEnv(t)
	adminToken := env.token(env.user(env.adminID), 0)
	userToken := env.token(env.user(env.userID), time.Minute)

	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), userToken, nil), http.StatusOK)

	// Revocation is an administrative operation; a normal user must not be
	// able to revoke sessions even for their own account through this endpoint.
	assertSessionRevocationStatus(
		t,
		env.request(http.MethodPost, fmt.Sprintf("/api/users/%d/sessions/revoke", env.userID), userToken, nil),
		http.StatusForbidden,
	)

	rec := env.request(http.MethodPost, fmt.Sprintf("/api/users/%d/sessions/revoke", env.userID), adminToken, nil)
	assertSessionRevocationStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"revoked":true`) {
		t.Fatalf("unexpected revoke response: %q", rec.Body.String())
	}
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), userToken, nil), http.StatusUnauthorized)

	if got := env.user(env.userID).SessionVersion; got != 1 {
		t.Fatalf("SessionVersion after revoke = %d, want 1", got)
	}

	env.restart()
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), userToken, nil), http.StatusUnauthorized)

	newToken := env.token(env.user(env.userID), 0)
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), newToken, nil), http.StatusOK)

	// The verb-oriented alias is also available to administrative clients.
	rec = env.request(http.MethodPost, fmt.Sprintf("/api/users/%d/logout", env.userID), adminToken, nil)
	assertSessionRevocationStatus(t, rec, http.StatusOK)
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", env.userID), newToken, nil), http.StatusUnauthorized)
	if got := env.user(env.userID).SessionVersion; got != 2 {
		t.Fatalf("SessionVersion after alias revoke = %d, want 2", got)
	}
}

func TestSelfPasswordChangeKeepsChangingSessionAndRevokesOthers(t *testing.T) {
	env := newSessionRevocationEnv(t)
	selfPassword, err := users.HashPwd("SelfSessionOld!2026")
	if err != nil {
		t.Fatal(err)
	}
	self := &users.User{Username: "self-session-user", Password: selfPassword}
	if err := env.st.Users.Save(self); err != nil {
		t.Fatalf("save self user: %v", err)
	}

	currentToken := env.token(self, 0)
	otherToken := env.token(self, 90*time.Second)

	change := map[string]any{
		"what":             "user",
		"which":            []string{"password"},
		"current_password": "SelfSessionOld!2026",
		"data": map[string]any{
			"id":       self.ID,
			"username": "self-session-user",
			"password": "SelfSessionNew!2026",
		},
	}
	rec := env.request(http.MethodPut, fmt.Sprintf("/api/users/%d", self.ID), currentToken, change)
	assertSessionRevocationStatus(t, rec, http.StatusOK)
	if got := rec.Header().Get("X-Renew-Token"); got != "true" {
		t.Fatalf("X-Renew-Token = %q, want true", got)
	}

	// The exact request session is recorded as the survivor and remains usable.
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", self.ID), currentToken, nil), http.StatusOK)

	// Every other prior session is rejected immediately.
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", self.ID), otherToken, nil), http.StatusUnauthorized)

	renewRec := env.request(http.MethodPost, "/api/renew", currentToken, nil)
	assertSessionRevocationStatus(t, renewRec, http.StatusOK)
	rotatedToken := strings.TrimSpace(renewRec.Body.String())
	if rotatedToken == "" || rotatedToken == currentToken {
		t.Fatalf("renew did not return a rotated token: %q", rotatedToken)
	}
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", self.ID), rotatedToken, nil), http.StatusOK)

	env.restart()
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", self.ID), otherToken, nil), http.StatusUnauthorized)
	assertSessionRevocationStatus(t, env.request(http.MethodGet, fmt.Sprintf("/api/users/%d", self.ID), rotatedToken, nil), http.StatusOK)
}

func TestRevocationDoesNotCancelInFlightOperation(t *testing.T) {
	root := t.TempDir()
	userScope := filepath.Join(root, "user")
	if err := os.MkdirAll(userScope, 0o755); err != nil {
		t.Fatal(err)
	}
	key := []byte("in-flight-revocation-key")
	perm := users.Permissions{Create: true}
	st := scopedUserStorage(t, userScope, perm, key)
	token := signToken(t, perm, key)

	entered := make(chan struct{})
	release := make(chan struct{})
	blocking := withUser(func(w http.ResponseWriter, _ *http.Request, _ *data) (int, error) {
		close(entered)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
			t.Error("in-flight handler was not released")
			return http.StatusInternalServerError, nil
		}
		w.WriteHeader(http.StatusNoContent)
		return http.StatusNoContent, nil
	})
	handler := handle(blocking, "", st, &settings.Server{})

	req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	req.Header.Set("X-Auth", token)
	rec := httptest.NewRecorder()
	done := make(chan int, 1)
	go func() {
		handler.ServeHTTP(rec, req)
		done <- rec.Code
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight request")
	}

	if err := st.Users.RevokeSessions(1); err != nil {
		t.Fatalf("revoke while request is in flight: %v", err)
	}
	close(release)

	select {
	case code := <-done:
		if code != http.StatusNoContent {
			t.Fatalf("in-flight operation status = %d, want %d", code, http.StatusNoContent)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight operation to finish")
	}

	nextReq := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	nextReq.Header.Set("X-Auth", token)
	nextRec := httptest.NewRecorder()
	handler.ServeHTTP(nextRec, nextReq)
	if nextRec.Code != http.StatusUnauthorized {
		t.Fatalf("next request after revocation status = %d, want 401", nextRec.Code)
	}
}
