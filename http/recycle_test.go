package fbhttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/filebrowser/filebrowser/v2/diskcache"
	"github.com/filebrowser/filebrowser/v2/recycle"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/share"
	"github.com/filebrowser/filebrowser/v2/users"
)

func TestRecycleHTTPFlowShareInvalidationRestoreAndConflict(t *testing.T) {
	root := t.TempDir()
	userScope := filepath.Join(root, "user")
	if err := os.MkdirAll(userScope, 0o755); err != nil {
		t.Fatal(err)
	}

	key := []byte("recycle-test-key")
	perm := users.Permissions{Delete: true, Download: true, Share: true}
	st := scopedUserStorage(t, userScope, perm, key)
	st.Recycle.Root = filepath.Join(root, recycle.DirName)
	signed := signToken(t, perm, key)
	server := &settings.Server{Root: root}

	originalContent := []byte("recycle me")
	if err := os.WriteFile(filepath.Join(userScope, "hello.txt"), originalContent, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.Share.Save(&share.Link{Hash: "recycle-share", UserID: 1, Path: "/hello.txt"}); err != nil {
		t.Fatal(err)
	}

	deleteReq := httptest.NewRequest(http.MethodDelete, "/hello.txt", http.NoBody)
	deleteReq.Header.Set("X-Auth", signed)
	deleteRec := httptest.NewRecorder()
	handle(resourceDeleteHandler(diskcache.NewNoOp()), "", st, server).ServeHTTP(deleteRec, deleteReq)
	if deleteRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /hello.txt = %d, body=%s", deleteRec.Code, deleteRec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(userScope, "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("original file should be moved away: %v", err)
	}
	if _, err := st.Share.GetByHash("recycle-share"); err == nil {
		t.Fatal("share metadata should be deleted with the recycled file")
	}

	publicReq := httptest.NewRequest(http.MethodGet, "/api/public/dl/recycle-share/hello.txt", http.NoBody)
	publicRec := httptest.NewRecorder()
	handle(publicDlHandler, "/api/public/dl/", st, server).ServeHTTP(publicRec, publicReq)
	if publicRec.Code != http.StatusNotFound {
		t.Fatalf("public download after recycle = %d, want 404; body=%s", publicRec.Code, publicRec.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/recycle/items", http.NoBody)
	listReq.Header.Set("X-Auth", signed)
	listRec := httptest.NewRecorder()
	handle(recycleListHandler, "/api/recycle", st, server).ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list recycle = %d, body=%s", listRec.Code, listRec.Body.String())
	}
	var list recycleListResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 1 || len(list.Items) != 1 {
		t.Fatalf("expected one recycle item, got %+v", list)
	}
	item := list.Items[0]
	if item.OriginalPath != "/hello.txt" || item.Size != int64(len(originalContent)) || item.Name != "hello.txt" {
		t.Fatalf("unexpected item representation: %+v", item)
	}

	restoreReq := httptest.NewRequest(http.MethodPost, "/restore", http.NoBody)
	restoreReq = mux.SetURLVars(restoreReq, map[string]string{"id": item.ID})
	restoreReq.Header.Set("X-Auth", signed)
	restoreRec := httptest.NewRecorder()
	handle(recycleRestoreHandler, "/api/recycle", st, server).ServeHTTP(restoreRec, restoreReq)
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("restore = %d, body=%s", restoreRec.Code, restoreRec.Body.String())
	}
	restoredContent, err := os.ReadFile(filepath.Join(userScope, "hello.txt"))
	if err != nil {
		t.Fatalf("restored file missing: %v", err)
	}
	if string(restoredContent) != string(originalContent) {
		t.Fatalf("restored content = %q, want %q", restoredContent, originalContent)
	}

	// A second deletion followed by a competing same-name file must fail with
	// 409 and preserve the existing data.
	if err := os.WriteFile(filepath.Join(userScope, "conflict.txt"), []byte("to-delete"), 0o644); err != nil {
		t.Fatal(err)
	}
	conflictDeleteReq := httptest.NewRequest(http.MethodDelete, "/conflict.txt", http.NoBody)
	conflictDeleteReq.Header.Set("X-Auth", signed)
	conflictDeleteRec := httptest.NewRecorder()
	handle(resourceDeleteHandler(diskcache.NewNoOp()), "", st, server).ServeHTTP(conflictDeleteRec, conflictDeleteReq)
	if conflictDeleteRec.Code != http.StatusNoContent {
		t.Fatalf("second delete = %d, body=%s", conflictDeleteRec.Code, conflictDeleteRec.Body.String())
	}
	replacement := []byte("must-not-be-overwritten")
	if err := os.WriteFile(filepath.Join(userScope, "conflict.txt"), replacement, 0o644); err != nil {
		t.Fatal(err)
	}

	listReq2 := httptest.NewRequest(http.MethodGet, "/api/recycle/items", http.NoBody)
	listReq2.Header.Set("X-Auth", signed)
	listRec2 := httptest.NewRecorder()
	handle(recycleListHandler, "/api/recycle", st, server).ServeHTTP(listRec2, listReq2)
	var list2 recycleListResponse
	if err := json.Unmarshal(listRec2.Body.Bytes(), &list2); err != nil {
		t.Fatal(err)
	}
	if list2.Count != 1 {
		t.Fatalf("expected one active conflict item, got %+v", list2)
	}
	conflictItemID := list2.Items[0].ID

	conflictRestoreReq := httptest.NewRequest(http.MethodPost, "/restore", http.NoBody)
	conflictRestoreReq = mux.SetURLVars(conflictRestoreReq, map[string]string{"id": conflictItemID})
	conflictRestoreReq.Header.Set("X-Auth", signed)
	conflictRestoreRec := httptest.NewRecorder()
	handle(recycleRestoreHandler, "/api/recycle", st, server).ServeHTTP(conflictRestoreRec, conflictRestoreReq)
	if conflictRestoreRec.Code != http.StatusConflict {
		t.Fatalf("conflicting restore = %d, want 409; body=%s", conflictRestoreRec.Code, conflictRestoreRec.Body.String())
	}
	if !strings.Contains(conflictRestoreRec.Body.String(), "already exists") {
		t.Fatalf("conflict response should explain the cause: %s", conflictRestoreRec.Body.String())
	}
	current, err := os.ReadFile(filepath.Join(userScope, "conflict.txt"))
	if err != nil || string(current) != string(replacement) {
		t.Fatalf("existing file was not preserved: content=%q err=%v", current, err)
	}

	purgeReq := httptest.NewRequest(http.MethodDelete, "/purge", http.NoBody)
	purgeReq = mux.SetURLVars(purgeReq, map[string]string{"id": conflictItemID})
	purgeReq.Header.Set("X-Auth", signed)
	purgeRec := httptest.NewRecorder()
	handle(recyclePurgeHandler, "/api/recycle", st, server).ServeHTTP(purgeRec, purgeReq)
	if purgeRec.Code != http.StatusOK {
		t.Fatalf("purge = %d, body=%s", purgeRec.Code, purgeRec.Body.String())
	}
	listReq3 := httptest.NewRequest(http.MethodGet, "/api/recycle/items", http.NoBody)
	listReq3.Header.Set("X-Auth", signed)
	listRec3 := httptest.NewRecorder()
	handle(recycleListHandler, "/api/recycle", st, server).ServeHTTP(listRec3, listReq3)
	var list3 recycleListResponse
	if err := json.Unmarshal(listRec3.Body.Bytes(), &list3); err != nil {
		t.Fatal(err)
	}
	if list3.Count != 0 {
		t.Fatalf("expected emptied own bin, got %+v", list3)
	}
}

func TestRecycleAdminCanListAndPurgeOtherUser(t *testing.T) {
	root := t.TempDir()
	adminScope := filepath.Join(root, "admin")
	if err := os.MkdirAll(adminScope, 0o755); err != nil {
		t.Fatal(err)
	}
	key := []byte("admin-recycle-key")
	adminPerm := users.Permissions{Admin: true, Delete: true}
	st := scopedUserStorage(t, adminScope, adminPerm, key)
	st.Recycle.Root = filepath.Join(root, recycle.DirName)
	adminToken := signToken(t, adminPerm, key)
	server := &settings.Server{Root: root}

	otherSource := filepath.Join(root, "other-user-file.txt")
	if err := os.WriteFile(otherSource, []byte("other user data"), 0o644); err != nil {
		t.Fatal(err)
	}
	otherItem, err := st.Recycle.Delete(recycle.DeleteRequest{
		UserID:       2,
		Username:     "bob",
		OriginalPath: "/other-user-file.txt",
		SourcePath:   otherSource,
	})
	if err != nil {
		t.Fatal(err)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/recycle/items?all=true", http.NoBody)
	listReq.Header.Set("X-Auth", adminToken)
	listRec := httptest.NewRecorder()
	handle(recycleListHandler, "/api/recycle", st, server).ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("admin list = %d body=%s", listRec.Code, listRec.Body.String())
	}
	var list recycleListResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 1 || list.Items[0].UserID != 2 || list.Items[0].Username != "bob" {
		t.Fatalf("admin should see bob's item: %+v", list)
	}

	purgeReq := httptest.NewRequest(http.MethodDelete, "/purge", http.NoBody)
	purgeReq = mux.SetURLVars(purgeReq, map[string]string{"id": otherItem.ID})
	purgeReq.Header.Set("X-Auth", adminToken)
	purgeRec := httptest.NewRecorder()
	handle(recyclePurgeHandler, "/api/recycle", st, server).ServeHTTP(purgeRec, purgeReq)
	if purgeRec.Code != http.StatusOK {
		t.Fatalf("admin purge = %d body=%s", purgeRec.Code, purgeRec.Body.String())
	}
	if _, err := st.Recycle.Get(otherItem.ID); err == nil {
		t.Fatal("admin purge should remove other user's metadata")
	}
}

func TestRecycleSettingsRoundTrip(t *testing.T) {
	root := t.TempDir()
	userScope := filepath.Join(root, "user")
	if err := os.MkdirAll(userScope, 0o755); err != nil {
		t.Fatal(err)
	}
	key := []byte("settings-recycle-key")
	perm := users.Permissions{Admin: true}
	st := scopedUserStorage(t, userScope, perm, key)
	token := signToken(t, perm, key)
	server := &settings.Server{Root: root}

	getReq := httptest.NewRequest(http.MethodGet, "/settings", http.NoBody)
	getReq.Header.Set("X-Auth", token)
	getRec := httptest.NewRecorder()
	handle(settingsGetHandler, "", st, server).ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get settings = %d body=%s", getRec.Code, getRec.Body.String())
	}
	var settingsData settingsData
	if err := json.Unmarshal(getRec.Body.Bytes(), &settingsData); err != nil {
		t.Fatal(err)
	}
	if settingsData.RecycleRetentionDays != recycle.DefaultRetentionDays {
		t.Fatalf("default retention = %d, want %d", settingsData.RecycleRetentionDays, recycle.DefaultRetentionDays)
	}
	settingsData.RecycleRetentionDays = 7
	settingsData.RecycleQuotaBytes = 1024 * 1024 * 100
	body, err := json.Marshal(settingsData)
	if err != nil {
		t.Fatal(err)
	}
	putReq := httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(string(body)))
	putReq.Header.Set("X-Auth", token)
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	handle(settingsPutHandler, "", st, server).ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("put settings = %d body=%s", putRec.Code, putRec.Body.String())
	}
	saved, err := st.Settings.Get()
	if err != nil {
		t.Fatal(err)
	}
	if saved.RecycleRetentionDays != 7 || saved.RecycleQuotaBytes != 1024*1024*100 {
		t.Fatalf("saved recycle policy = %d days, %d bytes", saved.RecycleRetentionDays, saved.RecycleQuotaBytes)
	}
}
