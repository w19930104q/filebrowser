package fbhttp

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"

	fberrors "github.com/filebrowser/filebrowser/v2/errors"
	"github.com/filebrowser/filebrowser/v2/recycle"
)

type recycleItemResponse struct {
	ID           string    `json:"id"`
	UserID       uint      `json:"userID"`
	Username     string    `json:"username"`
	OriginalPath string    `json:"originalPath"`
	Name         string    `json:"name"`
	IsDir        bool      `json:"isDir"`
	Size         int64     `json:"size"`
	DeletedAt    time.Time `json:"deletedAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

type recycleListResponse struct {
	Items         []recycleItemResponse `json:"items"`
	Count         int                   `json:"count"`
	TotalBytes    int64                 `json:"totalBytes"`
	QuotaBytes    int64                 `json:"quotaBytes"`
	RetentionDays int                   `json:"retentionDays"`
}

func toRecycleItemResponse(item *recycle.Item, retentionDays int) recycleItemResponse {
	if retentionDays <= 0 {
		retentionDays = recycle.DefaultRetentionDays
	}
	return recycleItemResponse{
		ID:           item.ID,
		UserID:       item.UserID,
		Username:     item.Username,
		OriginalPath: item.OriginalPath,
		Name:         item.OriginalName,
		IsDir:        item.IsDir,
		Size:         item.Size,
		DeletedAt:    item.DeletedAt,
		ExpiresAt:    item.DeletedAt.Add(time.Duration(retentionDays) * 24 * time.Hour),
	}
}

func recycleHasDeletePermission(d *data) bool {
	return d.user.Perm.Admin || d.user.Perm.Delete
}

func recycleItemAllowed(d *data, item *recycle.Item) bool {
	return d.user.Perm.Admin || item.UserID == d.user.ID
}

var recycleListHandler = withUser(func(w http.ResponseWriter, r *http.Request, d *data) (int, error) {
	if !recycleHasDeletePermission(d) {
		return http.StatusForbidden, nil
	}

	query := r.URL.Query()
	allUsers := d.user.Perm.Admin && query.Get("all") == "true"
	userID := d.user.ID

	if d.user.Perm.Admin {
		if rawUserID := query.Get("userID"); rawUserID != "" {
			parsed, err := strconv.ParseUint(rawUserID, 10, 64)
			if err != nil {
				return http.StatusBadRequest, err
			}
			userID = uint(parsed)
			allUsers = false
		} else if allUsers {
			userID = 0
		}
	}

	items, err := d.store.Recycle.List(userID, allUsers)
	if err != nil {
		return http.StatusInternalServerError, err
	}

	response := recycleListResponse{
		Items:         make([]recycleItemResponse, 0, len(items)),
		QuotaBytes:    d.settings.RecycleQuotaBytes,
		RetentionDays: d.settings.RecycleRetentionDays,
	}
	for _, item := range items {
		response.Items = append(response.Items, toRecycleItemResponse(item, d.settings.RecycleRetentionDays))
		response.TotalBytes += item.Size
	}
	response.Count = len(response.Items)

	return renderJSON(w, r, response)
})

var recycleRestoreHandler = withUser(func(w http.ResponseWriter, r *http.Request, d *data) (int, error) {
	if !recycleHasDeletePermission(d) {
		return http.StatusForbidden, nil
	}

	id := mux.Vars(r)["id"]
	if id == "" {
		return http.StatusBadRequest, fberrors.ErrInvalidRequestParams
	}

	item, err := d.store.Recycle.Get(id)
	if err != nil {
		return errToStatus(err), err
	}
	if !recycleItemAllowed(d, item) {
		return http.StatusForbidden, nil
	}

	targetPath := d.user.FullPath(item.OriginalPath)
	restored, err := d.store.Recycle.Restore(id, targetPath)
	if err != nil {
		return errToStatus(err), err
	}

	return renderJSON(w, r, toRecycleItemResponse(restored, d.settings.RecycleRetentionDays))
})

var recyclePurgeHandler = withUser(func(w http.ResponseWriter, r *http.Request, d *data) (int, error) {
	if !recycleHasDeletePermission(d) {
		return http.StatusForbidden, nil
	}

	id := mux.Vars(r)["id"]
	if id == "" {
		return http.StatusBadRequest, fberrors.ErrInvalidRequestParams
	}

	item, err := d.store.Recycle.Get(id)
	if err != nil {
		return errToStatus(err), err
	}
	if !recycleItemAllowed(d, item) {
		return http.StatusForbidden, nil
	}

	if err := d.store.Recycle.Purge(id); err != nil {
		return errToStatus(err), err
	}

	return renderJSON(w, r, map[string]string{"id": id, "status": "purged"})
})

var recycleEmptyHandler = withUser(func(w http.ResponseWriter, r *http.Request, d *data) (int, error) {
	if !recycleHasDeletePermission(d) {
		return http.StatusForbidden, nil
	}

	query := r.URL.Query()
	if d.user.Perm.Admin && query.Get("all") == "true" {
		removed, err := d.store.Recycle.PurgeAll()
		if err != nil {
			return http.StatusInternalServerError, err
		}
		return renderJSON(w, r, map[string]int{"removed": removed})
	}

	userID := d.user.ID
	if d.user.Perm.Admin {
		if rawUserID := query.Get("userID"); rawUserID != "" {
			parsed, err := strconv.ParseUint(rawUserID, 10, 64)
			if err != nil {
				return http.StatusBadRequest, err
			}
			userID = uint(parsed)
		}
	}

	removed, err := d.store.Recycle.PurgeUser(userID)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	return renderJSON(w, r, map[string]int{"removed": removed})
})

var recycleCleanupHandler = withAdmin(func(w http.ResponseWriter, r *http.Request, d *data) (int, error) {
	removed, err := d.store.Recycle.CleanExpired(time.Now())
	if err != nil {
		return http.StatusInternalServerError, err
	}
	return renderJSON(w, r, map[string]int{"removed": removed})
})
