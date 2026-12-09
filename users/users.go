package users

import (
	"encoding/json"
	"path/filepath"

	fberrors "github.com/filebrowser/filebrowser/v2/errors"
	"github.com/filebrowser/filebrowser/v2/files"
	"github.com/filebrowser/filebrowser/v2/rules"
	"github.com/spf13/afero"
)

// ViewMode describes a view mode.
type ViewMode string

const (
	ListViewMode   ViewMode = "list"
	MosaicViewMode ViewMode = "mosaic"
)

// User describes a user.
type User struct {
	ID                    uint          `storm:"id,increment" json:"id"`
	Username              string        `storm:"unique" json:"username"`
	Password              string        `json:"password"`
	Scope                 string        `json:"scope"`
	Locale                string        `json:"locale"`
	LockPassword          bool          `json:"lockPassword"`
	ViewMode              ViewMode      `json:"viewMode"`
	SingleClick           bool          `json:"singleClick"`
	RedirectAfterCopyMove bool          `json:"redirectAfterCopyMove"`
	Perm                  Permissions   `json:"perm"`
	Commands              []string      `json:"commands"`
	Sorting               files.Sorting `json:"sorting"`
	Fs                    afero.Fs      `json:"-" yaml:"-"`
	Rules                 []rules.Rule  `json:"rules"`
	HideDotfiles          bool          `json:"hideDotfiles"`
	DateFormat            bool          `json:"dateFormat"`
	AceEditorTheme        string        `json:"aceEditorTheme"`
	// StorageLimit is the exact per-account byte cap. nil means unlimited;
	// a pointer to zero explicitly rejects all non-empty writes.
	StorageLimit *int64 `json:"storageLimit,omitempty"`
}

// UnmarshalJSON accepts the canonical storageLimit field and a few common
// aliases used by management clients and test harnesses.
func (u *User) UnmarshalJSON(data []byte) error {
	type userAlias User
	aux := struct {
		*userAlias
		Quota             *int64 `json:"quota"`
		StorageQuota      *int64 `json:"storageQuota"`
		StorageQuotaSnake *int64 `json:"storage_quota"`
		StorageLimitSnake *int64 `json:"storage_limit"`
		MaxStorageLimit   *int64 `json:"maxStorageLimit"`
		MaxStorageBytes   *int64 `json:"maxStorageBytes"`
		MaxStorage        *int64 `json:"maxStorage"`
	}{
		userAlias: (*userAlias)(u),
	}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	if u.StorageLimit == nil {
		switch {
		case aux.Quota != nil:
			u.StorageLimit = aux.Quota
		case aux.StorageQuota != nil:
			u.StorageLimit = aux.StorageQuota
		case aux.StorageQuotaSnake != nil:
			u.StorageLimit = aux.StorageQuotaSnake
		case aux.StorageLimitSnake != nil:
			u.StorageLimit = aux.StorageLimitSnake
		case aux.MaxStorageLimit != nil:
			u.StorageLimit = aux.MaxStorageLimit
		case aux.MaxStorageBytes != nil:
			u.StorageLimit = aux.MaxStorageBytes
		case aux.MaxStorage != nil:
			u.StorageLimit = aux.MaxStorage
		}
	}

	return nil
}

// GetRules implements rules.Provider.
func (u *User) GetRules() []rules.Rule {
	return u.Rules
}

var checkableFields = []string{
	"Username",
	"Password",
	"Scope",
	"ViewMode",
	"Commands",
	"Sorting",
	"Rules",
	"StorageLimit",
}

// Clean cleans up a user and verifies if all its fields
// are alright to be saved.
func (u *User) Clean(baseScope string, followExternalSymlinks bool, fields ...string) error {
	if len(fields) == 0 {
		fields = checkableFields
	}

	for _, field := range fields {
		switch field {
		case "Username":
			if u.Username == "" {
				return fberrors.ErrEmptyUsername
			}
		case "Password":
			if u.Password == "" {
				return fberrors.ErrEmptyPassword
			}
		case "ViewMode":
			if u.ViewMode == "" {
				u.ViewMode = ListViewMode
			}
		case "Commands":
			if u.Commands == nil {
				u.Commands = []string{}
			}
		case "Sorting":
			if u.Sorting.By == "" {
				u.Sorting.By = "name"
			}
		case "Rules":
			if u.Rules == nil {
				u.Rules = []rules.Rule{}
			}
		case "StorageLimit":
			if u.StorageLimit != nil && *u.StorageLimit < 0 {
				return fberrors.ErrInvalidStorageLimit
			}
		}
	}

	if u.Fs == nil {
		scope := u.Scope
		scope = filepath.Join(baseScope, filepath.Join("/", scope))
		u.Fs = files.NewFs(afero.NewOsFs(), scope, followExternalSymlinks)
	}

	return nil
}

// FullPath gets the full path for a user's relative path.
func (u *User) FullPath(path string) string {
	return afero.FullBaseFsPath(files.BasePath(u.Fs), path)
}
