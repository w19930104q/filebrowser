package fbhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"sync"

	"github.com/redis/go-redis/v9"

	"github.com/filebrowser/filebrowser/v2/users"
)

// redisUploadSession is the JSON value stored for a user-aware Redis upload.
// The legacy plain-integer value remains readable for sessions created before
// this schema.
type redisUploadSession struct {
	UserID      uint   `json:"userID"`
	VirtualPath string `json:"virtualPath"`
	RealPath    string `json:"realPath"`
	Size        int64  `json:"size"`
}

// redisUploadCache is an upload cache for multi replica deployments
type redisUploadCache struct {
	client   *redis.Client
	gates    *uploadGateRegistry
	removers sync.Map // real path -> func() error
	owners   sync.Map // real path -> user ID
}

func newRedisUploadCache(redisURL string) (*redisUploadCache, error) {
	if redisURL == "" {
		return nil, fmt.Errorf("redis URL is required")
	}

	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("invalid redis URL: %w", err)
	}

	client := redis.NewClient(opts)

	// Test connection
	if err := client.Ping(context.Background()).Err(); err != nil {
		return nil, fmt.Errorf("failed to connect to redis: %w", err)
	}

	return &redisUploadCache{
		client: client,
		gates:  newUploadGateRegistry(),
	}, nil
}

func (c *redisUploadCache) filePathKey(filePath string) string {
	return "filebrowser:upload:" + filePath
}

func (c *redisUploadCache) userIndexKey(userID uint) string {
	return fmt.Sprintf("filebrowser:upload:user:%d", userID)
}

// Register stores the upload length. The scoped removal callback is retained
// for uploads handled by this process; RegisterUser stores the metadata needed
// to clean sessions from another deletion request or replica.
func (c *redisUploadCache) Register(filePath string, fileSize int64, remove func() error) {
	if remove != nil {
		c.removers.Store(filePath, remove)
	}

	err := c.client.Set(context.Background(), c.filePathKey(filePath), fileSize, uploadCacheTTL).Err()
	if err != nil {
		log.Printf("failed to register upload in redis cache: %v", err)
	}
}

func (c *redisUploadCache) RegisterUser(userID uint, virtualPath string, filePath string, fileSize int64, remove func() error) {
	if remove != nil {
		c.removers.Store(filePath, remove)
	}
	c.owners.Store(filePath, userID)

	session := redisUploadSession{
		UserID:      userID,
		VirtualPath: virtualPath,
		RealPath:    filePath,
		Size:        fileSize,
	}
	payload, err := json.Marshal(session)
	if err != nil {
		log.Printf("failed to encode redis upload session: %v", err)
		return
	}

	ctx := context.Background()
	dataKey := c.filePathKey(filePath)
	indexKey := c.userIndexKey(userID)
	if err := c.client.Set(ctx, dataKey, payload, uploadCacheTTL).Err(); err != nil {
		log.Printf("failed to register upload in redis cache: %v", err)
		return
	}
	if err := c.client.SAdd(ctx, indexKey, filePath).Err(); err != nil {
		log.Printf("failed to index upload by user in redis cache: %v", err)
	}
	if err := c.client.Expire(ctx, indexKey, uploadCacheTTL).Err(); err != nil {
		log.Printf("failed to refresh user upload index in redis cache: %v", err)
	}
}

func (c *redisUploadCache) Complete(filePath string) {
	ctx := context.Background()
	dataKey := c.filePathKey(filePath)
	if err := c.client.Del(ctx, dataKey).Err(); err != nil {
		log.Printf("failed to complete upload in redis cache: %v", err)
	}

	if owner, ok := c.owners.LoadAndDelete(filePath); ok {
		if err := c.client.SRem(ctx, c.userIndexKey(owner.(uint)), filePath).Err(); err != nil {
			log.Printf("failed to remove upload from user index in redis cache: %v", err)
		}
	}
	c.removers.Delete(filePath)
}

func (c *redisUploadCache) GetLength(filePath string) (int64, error) {
	result, err := c.client.Get(context.Background(), c.filePathKey(filePath)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return 0, fmt.Errorf("no active upload found for the given path")
		}
		return 0, fmt.Errorf("redis error: %w", err)
	}

	var session redisUploadSession
	if err := json.Unmarshal([]byte(result), &session); err == nil {
		c.Touch(filePath)
		return session.Size, nil
	}

	size, err := strconv.ParseInt(result, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid upload length in cache: %w", err)
	}

	c.Touch(filePath)
	return size, nil
}

func (c *redisUploadCache) Touch(filePath string) {
	ctx := context.Background()
	if err := c.client.Expire(ctx, c.filePathKey(filePath), uploadCacheTTL).Err(); err != nil {
		log.Printf("failed to touch upload in redis cache: %v", err)
	}
	if owner, ok := c.owners.Load(filePath); ok {
		if err := c.client.Expire(ctx, c.userIndexKey(owner.(uint)), uploadCacheTTL).Err(); err != nil {
			log.Printf("failed to touch user upload index in redis cache: %v", err)
		}
	}
}

func (c *redisUploadCache) BeginUserUpload(userID uint) (UploadLease, error) {
	return c.gates.begin(userID)
}

func (c *redisUploadCache) CleanupUserUploads(ctx context.Context, user *users.User) error {
	waitForActive := c.gates.startDeletion(user.ID)

	activeDone := make(chan struct{})
	go func() {
		waitForActive()
		close(activeDone)
	}()

	select {
	case <-activeDone:
	case <-ctx.Done():
		return ctx.Err()
	}

	indexKey := c.userIndexKey(user.ID)
	members, err := c.client.SMembers(ctx, indexKey).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return fmt.Errorf("list upload sessions for user %d: %w", user.ID, err)
	}

	var removalErrs []error
	for _, realPath := range members {
		dataKey := c.filePathKey(realPath)
		raw, err := c.client.Get(ctx, dataKey).Bytes()
		if errors.Is(err, redis.Nil) {
			_ = c.client.SRem(ctx, indexKey, realPath).Err()
			continue
		}
		if err != nil {
			removalErrs = append(removalErrs, fmt.Errorf("read upload session %q: %w", realPath, err))
			continue
		}

		var session redisUploadSession
		_ = json.Unmarshal(raw, &session)

		removed := false
		if session.VirtualPath != "" && user.Fs != nil {
			if err := user.Fs.Remove(session.VirtualPath); err != nil && !os.IsNotExist(err) {
				removalErrs = append(removalErrs, fmt.Errorf("remove partial upload %q: %w", session.VirtualPath, err))
			} else {
				removed = true
			}
		}

		if !removed {
			if remove, ok := c.removers.Load(realPath); ok {
				if err := remove.(func() error)(); err != nil && !os.IsNotExist(err) {
					removalErrs = append(removalErrs, fmt.Errorf("remove partial upload %q: %w", realPath, err))
				}
			}
		}

		if err := c.client.Del(ctx, dataKey).Err(); err != nil {
			removalErrs = append(removalErrs, fmt.Errorf("delete upload cache key %q: %w", dataKey, err))
		}
		if err := c.client.SRem(ctx, indexKey, realPath).Err(); err != nil {
			removalErrs = append(removalErrs, fmt.Errorf("remove upload index member %q: %w", realPath, err))
		}
		c.removers.Delete(realPath)
		c.owners.Delete(realPath)
	}

	if err := c.client.Del(ctx, indexKey).Err(); err != nil {
		removalErrs = append(removalErrs, fmt.Errorf("delete user upload index: %w", err))
	}

	return errors.Join(removalErrs...)
}

func (c *redisUploadCache) ResetUserUploadDeletion(userID uint) {
	c.gates.reset(userID)
}

func (c *redisUploadCache) Close() {
	_ = c.client.Close()
}
