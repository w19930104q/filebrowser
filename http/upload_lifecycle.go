package fbhttp

import (
	"context"
	"errors"
	"io"
	"sync"
)

// ErrUserDeletionInProgress is returned to TUS requests that arrive after
// account deletion has started. The deletion flow owns the user's upload gate
// and terminates every transfer it was tracking.
var ErrUserDeletionInProgress = errors.New("user deletion is in progress")

// UploadLease represents one TUS operation associated with a user. The lease is
// released only after the handler has closed its file, so deletion can wait for
// all writes to stop before removing partial files.
type UploadLease interface {
	Context() context.Context
	End()
}

// uploadGateRegistry keeps the per-user quiescence state used by both upload
// cache backends. The Redis backend stores session metadata in Redis, but the
// active HTTP handlers still run in this process and need this local barrier.
type uploadGateRegistry struct {
	mu    sync.Mutex
	gates map[uint]*uploadGate
}

type uploadGate struct {
	mu       sync.Mutex
	deleting bool
	active   map[*uploadLeaseImpl]struct{}
	wg       sync.WaitGroup
}

type uploadLeaseImpl struct {
	gate   *uploadGate
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
}

func newUploadGateRegistry() *uploadGateRegistry {
	return &uploadGateRegistry{gates: make(map[uint]*uploadGate)}
}

func (r *uploadGateRegistry) gateFor(userID uint) *uploadGate {
	r.mu.Lock()
	defer r.mu.Unlock()

	gate := r.gates[userID]
	if gate == nil {
		gate = &uploadGate{active: make(map[*uploadLeaseImpl]struct{})}
		r.gates[userID] = gate
	}
	return gate
}

func (r *uploadGateRegistry) begin(userID uint) (UploadLease, error) {
	gate := r.gateFor(userID)

	gate.mu.Lock()
	defer gate.mu.Unlock()

	if gate.deleting {
		return nil, ErrUserDeletionInProgress
	}

	ctx, cancel := context.WithCancel(context.Background())
	lease := &uploadLeaseImpl{gate: gate, ctx: ctx, cancel: cancel}
	gate.active[lease] = struct{}{}
	gate.wg.Add(1)
	return lease, nil
}

// startDeletion marks the user as deleting and cancels every tracked transfer.
// The returned wait function blocks until all leased handlers have released
// their leases; because leases are deferred after file handles are closed,
// the caller can then remove files safely.
func (r *uploadGateRegistry) startDeletion(userID uint) func() {
	gate := r.gateFor(userID)

	gate.mu.Lock()
	gate.deleting = true
	leases := make([]*uploadLeaseImpl, 0, len(gate.active))
	for lease := range gate.active {
		leases = append(leases, lease)
	}
	gate.mu.Unlock()

	for _, lease := range leases {
		lease.cancel()
	}

	return gate.wg.Wait
}

func (r *uploadGateRegistry) reset(userID uint) {
	gate := r.gateFor(userID)
	gate.mu.Lock()
	gate.deleting = false
	gate.mu.Unlock()
}

type noopUploadLease struct{}

func (noopUploadLease) Context() context.Context { return context.Background() }
func (noopUploadLease) End()                     {}

type uploadLeaseBeginner interface {
	BeginUserUpload(userID uint) (UploadLease, error)
}

// beginUploadLease uses the deletion-aware cache when available. Caches that
// only implement the original UploadCache interface keep the old behavior.
func beginUploadLease(cache UploadCache, userID uint) (UploadLease, error) {
	if beginner, ok := cache.(uploadLeaseBeginner); ok {
		return beginner.BeginUserUpload(userID)
	}
	return noopUploadLease{}, nil
}

type userUploadRegistrar interface {
	RegisterUser(userID uint, virtualPath string, filePath string, fileSize int64, remove func() error)
}

// registerUserUpload records owner metadata when the cache supports it and
// falls back to the original path-only registration for compatibility.
func registerUserUpload(
	cache UploadCache,
	userID uint,
	virtualPath string,
	filePath string,
	fileSize int64,
	remove func() error,
) {
	if registrar, ok := cache.(userUploadRegistrar); ok {
		registrar.RegisterUser(userID, virtualPath, filePath, fileSize, remove)
		return
	}
	cache.Register(filePath, fileSize, remove)
}

func (l *uploadLeaseImpl) Context() context.Context {
	return l.ctx
}

func (l *uploadLeaseImpl) End() {
	l.once.Do(func() {
		l.cancel()
		l.gate.mu.Lock()
		delete(l.gate.active, l)
		l.gate.mu.Unlock()
		l.gate.wg.Done()
	})
}

// contextReader makes an in-flight request body read abort promptly when the
// deletion coordinator cancels the lease. A plain io.Copy over r.Body would
// otherwise remain blocked until the client finishes or disconnects.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	type readResult struct {
		n   int
		err error
	}

	// The buffered channel lets the blocked underlying read finish without
	// leaking the goroutine if cancellation wins the select.
	results := make(chan readResult, 1)
	go func() {
		n, err := r.r.Read(p)
		results <- readResult{n: n, err: err}
	}()

	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case result := <-results:
		return result.n, result.err
	}
}
