package search

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/spf13/afero"

	"github.com/filebrowser/filebrowser/v2/rules"
)

const maxQueryCacheEntries = 32

// Match is one search hit in the virtual path namespace of the filesystem.
type Match struct {
	Path string
	Info os.FileInfo
}

type entry struct {
	Path string
	Info os.FileInfo
}

type snapshot struct {
	entries []entry
}

// CheckerCacheKeyer allows an authorization checker with stable configuration
// to participate in the per-query result cache.
type CheckerCacheKeyer interface {
	SearchCacheKey() string
}

type queryCache struct {
	mu     sync.Mutex
	max    int
	items  map[string][]Match
	recent []string
}

func newQueryCache(max int) *queryCache {
	return &queryCache{max: max, items: make(map[string][]Match)}
}

func (c *queryCache) get(key string) ([]Match, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	matches, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.touchLocked(key)
	return matches, true
}

func (c *queryCache) put(key string, matches []Match) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.items[key]; exists {
		c.touchLocked(key)
		c.items[key] = matches
		return
	}

	c.items[key] = matches
	c.recent = append(c.recent, key)
	for len(c.recent) > c.max {
		oldest := c.recent[0]
		c.recent = c.recent[1:]
		delete(c.items, oldest)
	}
}

func (c *queryCache) touchLocked(key string) {
	for i, candidate := range c.recent {
		if candidate != key {
			continue
		}
		c.recent = append(c.recent[:i], c.recent[i+1:]...)
		c.recent = append(c.recent, key)
		return
	}
}

// Index reconciles one search root and caches exact query results for the
// current metadata snapshot. The cache is intentionally small: the performance
// requirement is for repeated identical queries, while arbitrary new queries
// still get a fresh bounded scan.
type Index struct {
	scope string

	mu    sync.Mutex
	snap  *snapshot
	cache *queryCache
}

type Registry struct {
	mu      sync.Mutex
	indexes map[string]*Index
}

var defaultRegistry = &Registry{indexes: make(map[string]*Index)}

func (r *Registry) get(key, scope string) *Index {
	r.mu.Lock()
	defer r.mu.Unlock()

	idx, ok := r.indexes[key]
	if !ok {
		idx = &Index{
			scope: scope,
			cache: newQueryCache(maxQueryCacheEntries),
		}
		r.indexes[key] = idx
	}
	return idx
}

func (r *Registry) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.indexes = make(map[string]*Index)
}

// ResetDefaultRegistry drops all cached snapshots and query results. It is
// primarily useful to tests that reuse process-wide state.
func ResetDefaultRegistry() {
	defaultRegistry.reset()
}

func filesystemKey(fsys afero.Fs) string {
	if _, ok := fsys.(*afero.OsFs); ok {
		// Search always appends the normalized scope to the key, so separate
		// OsFs wrapper instances over the same directory share one cache.
		return "afero.OsFs"
	}
	// Wrappers backed by a known local root can share one cache across the
	// per-request wrapper objects created by HTTP authentication.
	if provider, ok := fsys.(metadataRootProvider); ok {
		if root, supported := provider.SearchMetadataRoot("/"); supported && root != "" {
			return fmt.Sprintf("%T:root:%s", fsys, filepath.Clean(root))
		}
	}

	// Production request filesystems are fresh wrapper objects per request, but
	// they all report the same real root. Keying by that root preserves the
	// cache across HTTP requests.
	if realPath, ok := fsys.(interface{ RealPath(string) (string, error) }); ok {
		if root, err := realPath.RealPath("/"); err == nil && root != "" {
			// A wrapping filesystem may report its own lexical prefix rather
			// than the backing root. Use the wrapper instance in that case.
			if _, wrapped := fsys.(interface{ BasePathFs() *afero.BasePathFs }); wrapped {
				value := reflect.ValueOf(fsys)
				if value.Kind() == reflect.Ptr {
					return fmt.Sprintf("%T:ptr:%x", fsys, value.Pointer())
				}
			}
			return fmt.Sprintf("%T:%s", fsys, filepath.Clean(root))
		}
	}

	value := reflect.ValueOf(fsys)
	if value.Kind() == reflect.Ptr {
		return fmt.Sprintf("%T:%x", fsys, value.Pointer())
	}
	return fmt.Sprintf("%T:%v", fsys, fsys)
}

func normalizeScope(scope string) string {
	scope = filepath.ToSlash(filepath.Clean(scope))
	return path.Join("/", scope)
}

func virtualPath(filePath string) string {
	return path.Join("/", filepath.ToSlash(filepath.Clean(filePath)))
}

func (idx *Index) search(ctx context.Context, fsys afero.Fs, query string, checker rules.Checker, found func(string, os.FileInfo) error) error {
	if checker == nil {
		checker = allowAllChecker{}
	}

	options := parseSearch(query)
	snap, err := idx.reconcile(ctx, fsys)
	if err != nil {
		return err
	}

	cacheKey := query + "\x00" + checkerCacheKey(checker)
	if matches, ok := idx.cacheGet(cacheKey); ok {
		return emitMatches(idx.scope, matches, checker, found)
	}

	matches, err := idx.scan(ctx, fsys, snap, options, checker)
	if err != nil {
		return err
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].Path < matches[j].Path })

	idx.cachePut(cacheKey, matches, snap)
	return emitMatches(idx.scope, matches, checker, found)
}

func (idx *Index) reconcile(ctx context.Context, fsys afero.Fs) (*snapshot, error) {
	entries, err := collectEntries(ctx, fsys, idx.scope)
	if err != nil {
		return nil, err
	}

	next := &snapshot{entries: entries}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	if idx.snap != nil && entriesEqual(idx.snap.entries, next.entries) {
		return idx.snap, nil
	}

	idx.snap = next
	idx.cache = newQueryCache(maxQueryCacheEntries)
	return next, nil
}

func collectEntries(ctx context.Context, fsys afero.Fs, scope string) ([]entry, error) {
	if provider, ok := fsys.(metadataRootProvider); ok {
		if osRoot, supported := provider.SearchMetadataRoot(scope); supported {
			return collectOSEntries(ctx, osRoot, scope)
		}
	}
	if osRoot, ok := directOSScope(fsys, scope); ok {
		return collectOSEntries(ctx, osRoot, scope)
	}

	var entries []entry

	walkErr := afero.Walk(fsys, scope, func(filePath string, info os.FileInfo, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if walkErr != nil || info == nil {
			// One unreadable directory or entry must not abort the search.
			return nil
		}

		virtual := virtualPath(filePath)
		if virtual == scope {
			return nil
		}
		entries = append(entries, entry{Path: virtual, Info: info})
		return nil
	})
	if walkErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}
		// Walk errors for individual entries are already filtered by the
		// callback. Anything else is treated as an empty/partial tree rather
		// than failing the complete search.
		log.Printf("search: tree walk at %q ended early: %v", scope, walkErr)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func collectOSEntries(ctx context.Context, osRoot, scope string) ([]entry, error) {
	var entries []entry

	walkErr := filepath.WalkDir(osRoot, func(osPath string, dirEntry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if walkErr != nil || dirEntry == nil {
			return nil
		}
		if osPath == osRoot {
			return nil
		}

		info, err := dirEntry.Info()
		if err != nil || info == nil {
			return nil
		}
		relative, err := filepath.Rel(osRoot, osPath)
		if err != nil {
			return nil
		}
		virtualPath := path.Join(scope, filepath.ToSlash(relative))
		entries = append(entries, entry{Path: virtualPath, Info: info})
		return nil
	})
	if walkErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}
		log.Printf("search: OS tree walk at %q ended early: %v", osRoot, walkErr)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

// metadataRootProvider is implemented by production filesystem wrappers that
// know their on-disk root. Metadata reconciliation can use WalkDir directly;
// content opens still go through the supplied afero.Fs and its checks.
type metadataRootProvider interface {
	SearchMetadataRoot(scope string) (string, bool)
}

func directOSScope(fsys afero.Fs, scope string) (string, bool) {
	if _, ok := fsys.(*afero.OsFs); ok {
		return filepath.FromSlash(scope), true
	}
	return "", false
}

func entriesEqual(current, next []entry) bool {
	if len(current) != len(next) {
		return false
	}
	for i := range current {
		if current[i].Path != next[i].Path || !sameFileState(current[i].Info, next[i].Info) {
			return false
		}
	}
	return true
}

func (idx *Index) cacheGet(key string) ([]Match, bool) {
	idx.mu.Lock()
	cache := idx.cache
	idx.mu.Unlock()
	if cache == nil {
		return nil, false
	}
	return cache.get(key)
}

func (idx *Index) cachePut(key string, matches []Match, snap *snapshot) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.snap != snap || idx.cache == nil {
		return
	}
	idx.cache.put(key, matches)
}

func checkerCacheKey(checker rules.Checker) string {
	if keyer, ok := checker.(CheckerCacheKeyer); ok {
		return "policy:" + keyer.SearchCacheKey()
	}

	value := reflect.ValueOf(checker)
	if value.Kind() == reflect.Ptr {
		return fmt.Sprintf("checker:%T:%x", checker, value.Pointer())
	}
	return fmt.Sprintf("checker:%T:%v", checker, checker)
}

type allowAllChecker struct{}

func (allowAllChecker) Check(string) bool { return true }

func (idx *Index) scan(ctx context.Context, fsys afero.Fs, snap *snapshot, options *searchOptions, checker rules.Checker) ([]Match, error) {
	var matches []Match
	var contentCandidates []entry

	for _, candidate := range snap.entries {
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}
		if !checker.Check(candidate.Path) {
			continue
		}
		if !conditionsMatch(options.Conditions, candidate.Path) {
			continue
		}

		if len(options.Terms) == 0 {
			matches = append(matches, Match{Path: candidate.Path, Info: candidate.Info})
			continue
		}

		if fileNameContainsAny(candidate.Path, options.Terms, options.CaseSensitive) {
			matches = append(matches, Match{Path: candidate.Path, Info: candidate.Info})
			continue
		}

		if candidate.Info.IsDir() || hasSpecialMode(candidate.Info.Mode()) {
			continue
		}
		contentCandidates = append(contentCandidates, candidate)
	}

	if len(contentCandidates) == 0 {
		return matches, nil
	}

	workers := contentWorkerCount(len(contentCandidates))
	semaphore := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var matchMu sync.Mutex

	for _, candidate := range contentCandidates {
		if err := ctx.Err(); err != nil {
			wg.Wait()
			return nil, context.Cause(ctx)
		}

		select {
		case <-ctx.Done():
			wg.Wait()
			return nil, context.Cause(ctx)
		case semaphore <- struct{}{}:
		}

		wg.Add(1)
		go func(candidate entry) {
			defer wg.Done()
			defer func() { <-semaphore }()

			found, err := contentTermsMatch(ctx, fsys, candidate.Path, candidate.Info, options.Terms, options.CaseSensitive)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("search: skipping unreadable %q: %v", candidate.Path, err)
				}
				return
			}
			if !found {
				return
			}

			matchMu.Lock()
			matches = append(matches, Match{Path: candidate.Path, Info: candidate.Info})
			matchMu.Unlock()
		}(candidate)
	}

	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	return matches, nil
}

func contentWorkerCount(candidateCount int) int {
	if candidateCount == 0 {
		return 0
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > maxContentWorkers {
		workers = maxContentWorkers
	}
	if workers > candidateCount {
		workers = candidateCount
	}
	return workers
}

func conditionsMatch(conditions []condition, filePath string) bool {
	if len(conditions) == 0 {
		return true
	}
	for _, condition := range conditions {
		if condition(filePath) {
			return true
		}
	}
	return false
}

func fileNameContainsAny(filePath string, terms []string, caseSensitive bool) bool {
	name := path.Base(filePath)
	for _, term := range terms {
		if caseSensitive {
			if strings.Contains(name, term) {
				return true
			}
			continue
		}
		if strings.Contains(strings.ToLower(name), strings.ToLower(term)) {
			return true
		}
	}
	return false
}

func emitMatches(scope string, matches []Match, checker rules.Checker, found func(string, os.FileInfo) error) error {
	for _, match := range matches {
		if !checker.Check(match.Path) {
			continue
		}

		relativePath := strings.TrimPrefix(match.Path, scope)
		relativePath = strings.TrimPrefix(relativePath, "/")
		if err := found(relativePath, match.Info); err != nil {
			return err
		}
	}
	return nil
}
