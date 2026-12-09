package storage

import (
	"context"
	"fmt"

	fberrors "github.com/filebrowser/filebrowser/v2/errors"
	"github.com/filebrowser/filebrowser/v2/users"
)

// UserUploadCleaner removes active upload sessions and their partial files for
// a user during account deletion. The HTTP upload cache implements it.
type UserUploadCleaner interface {
	CleanupUserUploads(ctx context.Context, user *users.User) error
}

// UserUploadDeletionResetter releases the per-user deletion barrier when the
// cascade cannot finish and the account therefore remains usable.
type UserUploadDeletionResetter interface {
	ResetUserUploadDeletion(userID uint)
}

type uniqueAdminChecker interface {
	IsUniqueAdmin(user *users.User) bool
}

// DeleteUser removes an account and all server-owned state that belongs to it.
// The user's files are intentionally left in their scope: callers that need
// file removal must do so through a separate, explicit operation.
//
// The order matters: shares are removed before the account record so public
// links stop serving as early as possible, active uploads are terminated and
// their partial files removed next, and the user record is deleted last.
// Deleting the user record is what makes existing JWTs fail authentication on
// the next request.
func (s *Storage) DeleteUser(
	ctx context.Context,
	baseScope string,
	followExternalSymlinks bool,
	target interface{},
	uploads UserUploadCleaner,
) error {
	if s == nil || s.Users == nil {
		return fberrors.ErrNotExist
	}

	user, err := s.Users.Get(baseScope, followExternalSymlinks, target)
	if err != nil {
		return err
	}

	if checker, ok := s.Users.(uniqueAdminChecker); ok && checker.IsUniqueAdmin(user) {
		return fberrors.ErrRootUserDeletion
	}

	if s.Share != nil {
		if err := s.Share.DeleteByUserID(user.ID); err != nil {
			return fmt.Errorf("delete shares for user %d: %w", user.ID, err)
		}
	}

	if uploads != nil {
		if err := uploads.CleanupUserUploads(ctx, user); err != nil {
			if resetter, ok := uploads.(UserUploadDeletionResetter); ok {
				resetter.ResetUserUploadDeletion(user.ID)
			}
			return fmt.Errorf("clean up uploads for user %d: %w", user.ID, err)
		}
	}

	if err := s.Users.Delete(target); err != nil {
		if resetter, ok := uploads.(UserUploadDeletionResetter); ok {
			resetter.ResetUserUploadDeletion(user.ID)
		}
		return err
	}

	return nil
}
