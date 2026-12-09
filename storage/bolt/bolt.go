package bolt

import (
	"github.com/asdine/storm/v3"

	"github.com/filebrowser/filebrowser/v2/auth"
	"github.com/filebrowser/filebrowser/v2/recycle"
	"github.com/filebrowser/filebrowser/v2/settings"
	"github.com/filebrowser/filebrowser/v2/share"
	"github.com/filebrowser/filebrowser/v2/storage"
	"github.com/filebrowser/filebrowser/v2/users"
)

// NewStorage creates a storage.Storage based on Bolt DB.
func NewStorage(db *storm.DB) (*storage.Storage, error) {
	userStore := users.NewStorage(usersBackend{db: db})
	shareStore := share.NewStorage(shareBackend{db: db})
	settingsStore := settings.NewStorage(settingsBackend{db: db})
	authStore := auth.NewStorage(authBackend{db: db}, userStore)
	recycleStore := recycle.NewStore(recycleBackend{db: db})
	recycleService := recycle.NewService(recycleStore, func() (recycle.Config, error) {
		set, err := settings.NewStorage(settingsBackend{db: db}).Get()
		if err != nil {
			return recycle.Config{}, err
		}
		return recycle.Config{
			RetentionDays: set.RecycleRetentionDays,
			QuotaBytes:    set.RecycleQuotaBytes,
		}, nil
	})

	err := save(db, "version", 2)
	if err != nil {
		return nil, err
	}

	return &storage.Storage{
		Auth:     authStore,
		Users:    userStore,
		Share:    shareStore,
		Settings: settingsStore,
		Recycle:  recycleService,
	}, nil
}
