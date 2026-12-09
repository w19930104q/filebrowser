package search

import (
	"context"
	"os"

	"github.com/spf13/afero"

	"github.com/filebrowser/filebrowser/v2/rules"
)

// Search searches file names and the contents of text-like files for query.
//
// The query syntax and filename matching behavior remain compatible with the
// previous implementation: quoted phrases are one term, whitespace separates
// OR terms, and type: filters constrain the candidate paths. Content matches
// are added in addition to filename matches.
//
// Results are emitted through found in deterministic path order. Per-filesystem
// snapshots and a small exact-query cache make repeated identical searches fast;
// every search first reconciles metadata so create, modify, delete and rename
// operations are visible immediately.
func Search(ctx context.Context,
	fs afero.Fs, scope, query string, checker rules.Checker, found func(path string, f os.FileInfo) error) error {
	scope = normalizeScope(scope)
	cacheKey := filesystemKey(fs) + "\x00" + scope
	index := defaultRegistry.get(cacheKey, scope)
	return index.search(ctx, fs, query, checker, found)
}
