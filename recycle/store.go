package recycle

import (
	"errors"
	"io/fs"
	"sort"

	fberrors "github.com/filebrowser/filebrowser/v2/errors"
)

// Backend is the persistence interface for recycle metadata.
type Backend interface {
	All() ([]*Item, error)
	Get(id string) (*Item, error)
	Save(item *Item) error
	Delete(id string) error
}

// Store wraps a metadata backend with recycle-specific queries.
type Store struct {
	back Backend
}

func NewStore(back Backend) *Store {
	return &Store{back: back}
}

func (s *Store) All() ([]*Item, error) {
	items, err := s.back.All()
	if err != nil {
		return nil, err
	}
	sortItems(items)
	return items, nil
}

func (s *Store) Get(id string) (*Item, error) {
	item, err := s.back.Get(id)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fberrors.ErrNotExist) || errors.Is(err, ErrItemNotFound) {
			return nil, ErrItemNotFound
		}
		return nil, err
	}
	return item, nil
}

func (s *Store) Save(item *Item) error {
	return s.back.Save(item)
}

func (s *Store) Delete(id string) error {
	return s.back.Delete(id)
}

func (s *Store) FindByUserID(userID uint) ([]*Item, error) {
	items, err := s.All()
	if err != nil {
		return nil, err
	}
	result := make([]*Item, 0, len(items))
	for _, item := range items {
		if item.UserID == userID {
			result = append(result, item)
		}
	}
	return result, nil
}

func sortItems(items []*Item) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].DeletedAt.Equal(items[j].DeletedAt) {
			return items[i].ID > items[j].ID
		}
		return items[i].DeletedAt.After(items[j].DeletedAt)
	})
}
