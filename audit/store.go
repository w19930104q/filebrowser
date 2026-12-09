package audit

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.etcd.io/bbolt"
)

// DefaultMaxEntries is the default upper bound on stored audit records.
const DefaultMaxEntries = 1_000_000

const (
	eventsBucket = "events"
	metaBucket   = "meta"
	countKey     = "count"

	// queueSize bounds the in-memory backlog. Producers block when it is
	// full, so concurrent operations never lose records.
	queueSize = 8192
	// flushInterval is how often pending events are committed, and
	// flushBatchSize the commit size that triggers an early flush.
	flushInterval  = 100 * time.Millisecond
	flushBatchSize = 512
)

// Store is a persistent audit log backed by BoltDB. Writes are queued and
// committed asynchronously in batches, keeping Log cheap enough to call on
// hot paths such as file creation. Use Close to flush pending events and
// release the database file.
type Store struct {
	db *bbolt.DB

	ch      chan *Event
	trim    chan struct{}
	wg      sync.WaitGroup
	mu      sync.RWMutex // guards closed/ch against Log-after-Close
	closed  bool
	maxSize atomic.Int64
}

// Open opens (creating if necessary) the audit database at path and starts
// the background writer. maxEntries caps the number of retained records;
// values <= 0 select DefaultMaxEntries.
func Open(path string, maxEntries int64) (*Store, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}

	err = db.Update(func(tx *bbolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists([]byte(eventsBucket)); err != nil {
			return err
		}
		_, err := tx.CreateBucketIfNotExists([]byte(metaBucket))
		return err
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntries
	}

	s := &Store{
		db:   db,
		ch:   make(chan *Event, queueSize),
		trim: make(chan struct{}, 1),
	}
	s.maxSize.Store(maxEntries)

	s.wg.Add(1)
	go s.flusher()

	return s, nil
}

// SetMaxEntries updates the retention cap at runtime and schedules
// enforcement. Values <= 0 restore the default.
func (s *Store) SetMaxEntries(maxEntries int64) {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntries
	}
	s.maxSize.Store(maxEntries)
	select {
	case s.trim <- struct{}{}:
	default:
	}
}

// MaxEntries returns the current retention cap.
func (s *Store) MaxEntries() int64 {
	return s.maxSize.Load()
}

// Log queues an event for persistence. It never drops the event: if the
// queue is momentarily full the caller blocks until the background writer
// catches up, so concurrent operations are always all recorded. Events
// logged after Close are silently discarded.
func (s *Store) Log(ev *Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return
	}
	s.ch <- ev
}

// Close flushes all pending events and closes the database. It is safe to
// call once; concurrent Log calls either complete before Close or are
// discarded.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.ch)
	s.mu.Unlock()

	s.wg.Wait()
	return s.db.Close()
}

// Count returns the number of stored events.
func (s *Store) Count() (int, error) {
	var n int
	err := s.db.View(func(tx *bbolt.Tx) error {
		n = int(readCount(tx))
		return nil
	})
	return n, err
}

func (s *Store) flusher() {
	defer s.wg.Done()

	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()

	var batch []*Event
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := s.writeBatch(batch); err != nil {
			log.Printf("audit: failed to persist %d event(s): %v", len(batch), err)
		}
		batch = nil
	}

	for {
		select {
		case ev, ok := <-s.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, ev)
			if len(batch) >= flushBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-s.trim:
			flush()
			if err := s.enforceRetention(); err != nil {
				log.Printf("audit: failed to enforce retention: %v", err)
			}
		}
	}
}

// writeBatch appends events and enforces the retention cap in a single
// transaction, so the stored count always matches the bucket contents.
func (s *Store) writeBatch(events []*Event) error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket([]byte(eventsBucket))

		for _, ev := range events {
			id, err := b.NextSequence()
			if err != nil {
				return err
			}
			ev.ID = id

			var buf bytes.Buffer
			if err := gob.NewEncoder(&buf).Encode(ev); err != nil {
				return err
			}
			if err := b.Put(itob(id), buf.Bytes()); err != nil {
				return err
			}
		}

		count := readCount(tx) + uint64(len(events))

		if max := uint64(s.maxSize.Load()); count > max {
			count -= deleteOldest(b, count-max)
		}

		return writeCount(tx, count)
	})
}

// enforceRetention trims the log to the current cap. It runs when the cap
// is lowered at runtime; the steady-state path is covered by writeBatch.
func (s *Store) enforceRetention() error {
	return s.db.Update(func(tx *bbolt.Tx) error {
		count := readCount(tx)
		max := uint64(s.maxSize.Load())
		if count <= max {
			return nil
		}
		b := tx.Bucket([]byte(eventsBucket))
		count -= deleteOldest(b, count-max)
		return writeCount(tx, count)
	})
}

// deleteOldest removes up to n of the oldest (lowest-ID) events and returns
// how many were deleted.
func deleteOldest(b *bbolt.Bucket, n uint64) uint64 {
	var deleted uint64
	c := b.Cursor()
	// Always delete the current first key: advancing a cursor after Delete
	// would skip every other entry.
	for k, _ := c.First(); k != nil && deleted < n; k, _ = c.First() {
		_ = c.Delete()
		deleted++
	}
	return deleted
}

// Query returns the page of events matching f, newest first. When f has no
// criteria, only the requested page is decoded and the total is read from
// the maintained counter, so fetching the newest page is O(pageSize).
func (s *Store) Query(f Filter) (*Result, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 {
		f.PageSize = 50
	}

	res := &Result{
		Events:   []*Event{},
		Page:     f.Page,
		PageSize: f.PageSize,
	}

	err := s.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket([]byte(eventsBucket))
		c := b.Cursor()

		skip := (f.Page - 1) * f.PageSize
		matched := 0

		if f.empty() {
			// Fast path: no decoding except for the requested page.
			res.Total = int(readCount(tx))
			idx := 0
			for k, v := c.Last(); k != nil && len(res.Events) < f.PageSize; k, v = c.Prev() {
				if idx >= skip {
					res.Events = append(res.Events, decodeEvent(v))
				}
				idx++
			}
			return nil
		}

		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			ev := decodeEvent(v)
			if !matches(f, ev) {
				continue
			}
			if matched >= skip && len(res.Events) < f.PageSize {
				res.Events = append(res.Events, ev)
			}
			matched++
		}
		res.Total = matched
		return nil
	})
	if err != nil {
		return nil, err
	}

	return res, nil
}

func matches(f Filter, ev *Event) bool {
	if f.Actor != "" && ev.Actor != f.Actor {
		return false
	}
	if f.Action != "" && ev.Action != f.Action {
		return false
	}
	if f.PathPrefix != "" && !strings.HasPrefix(ev.Path, f.PathPrefix) {
		return false
	}
	if !f.From.IsZero() && ev.Time.Before(f.From) {
		return false
	}
	if !f.To.IsZero() && ev.Time.After(f.To) {
		return false
	}
	return true
}

func decodeEvent(v []byte) *Event {
	ev := &Event{}
	if err := gob.NewDecoder(bytes.NewReader(v)).Decode(ev); err != nil {
		// A corrupt record must not break auditing; surface it as an
		// empty placeholder rather than failing the whole query.
		return &Event{}
	}
	return ev
}

func readCount(tx *bbolt.Tx) uint64 {
	v := tx.Bucket([]byte(metaBucket)).Get([]byte(countKey))
	if len(v) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(v)
}

func writeCount(tx *bbolt.Tx, n uint64) error {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], n)
	return tx.Bucket([]byte(metaBucket)).Put([]byte(countKey), buf[:])
}

func itob(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}
