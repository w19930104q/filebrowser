package fbhttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/users"
)

func TestSearchHTTPStreamsChineseContentHit(t *testing.T) {
	root := t.TempDir()
	userScope := filepath.Join(root, "user")
	if err := os.MkdirAll(userScope, 0o755); err != nil {
		t.Fatal(err)
	}
	contentPath := filepath.Join(userScope, "meeting.txt")
	if err := os.WriteFile(contentPath, []byte("今天下午三点开会，请准时参加。"), 0o644); err != nil {
		t.Fatal(err)
	}

	key := []byte("search-http-test-signing-key")
	store := scopedUserStorage(t, userScope, users.Permissions{}, key)
	token := signToken(t, users.Permissions{}, key)

	query := url.Values{}
	query.Set("query", "下午三点")
	req := httptest.NewRequest(http.MethodGet, "/api/search/?"+query.Encode(), nil)
	req.Header.Set("X-Auth", token)
	rec := httptest.NewRecorder()

	handle(searchHandler, "/api/search", store, &settings.Server{}).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n") {
		if line == "" {
			continue
		}
		var item struct {
			Path string `json:"path"`
			Dir  bool   `json:"dir"`
		}
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("invalid JSON line %q: %v", line, err)
		}
		paths = append(paths, item.Path)
	}

	if !slices.Contains(paths, "meeting.txt") {
		t.Fatalf("Chinese content search did not return meeting.txt; paths=%v body=%s", paths, rec.Body.String())
	}
}
