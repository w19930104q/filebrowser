package bolt

import (
	"errors"

	"github.com/asdine/storm/v3"

	"github.com/filebrowser/filebrowser/v2/recycle"
)

type recycleBackend struct {
	db *storm.DB
}

func (b recycleBackend) All() ([]*recycle.Item, error) {
	var items []*recycle.Item
	err := b.db.All(&items)
	if errors.Is(err, storm.ErrNotFound) {
		return []*recycle.Item{}, nil
	}
	return items, err
}

func (b recycleBackend) Get(id string) (*recycle.Item, error) {
	var item recycle.Item
	if err := b.db.One("ID", id, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (b recycleBackend) Save(item *recycle.Item) error {
	return b.db.Save(item)
}

func (b recycleBackend) Delete(id string) error {
	err := b.db.DeleteStruct(&recycle.Item{ID: id})
	if errors.Is(err, storm.ErrNotFound) {
		return nil
	}
	return err
}
