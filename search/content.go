package search

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/spf13/afero"
)

const (
	contentChunkSize    = 1 << 20
	contentSniffSize    = 512
	maxContentWorkers   = 16
	contentScanAttempts = 3
)

type scanBuffers struct {
	read  []byte
	lower []byte
}

var scanBufferPool = sync.Pool{
	New: func() any {
		return &scanBuffers{
			read:  make([]byte, contentChunkSize),
			lower: make([]byte, contentChunkSize),
		}
	},
}

// textExtensions covers the formats users normally edit and search. The MIME
// sniff below also handles source and configuration files whose extension is
// not listed here.
var textExtensions = map[string]struct{}{
	".txt": {}, ".text": {}, ".md": {}, ".markdown": {}, ".mdx": {},
	".rst": {}, ".adoc": {}, ".asciidoc": {}, ".log": {}, ".orig": {},
	".csv": {}, ".tsv": {}, ".json": {}, ".jsonl": {}, ".ndjson": {},
	".yaml": {}, ".yml": {}, ".toml": {}, ".ini": {}, ".cfg": {},
	".conf": {}, ".config": {}, ".properties": {}, ".prop": {}, ".env": {},
	".xml": {}, ".xsl": {}, ".xslt": {}, ".html": {}, ".htm": {}, ".xhtml": {},
	".css": {}, ".scss": {}, ".sass": {}, ".less": {},
	".js": {}, ".mjs": {}, ".cjs": {}, ".jsx": {}, ".ts": {}, ".mts": {},
	".cts": {}, ".tsx": {}, ".vue": {}, ".svelte": {}, ".astro": {},
	".go": {}, ".mod": {}, ".sum": {}, ".py": {}, ".pyi": {},
	".java": {}, ".kt": {}, ".kts": {}, ".scala": {}, ".sc": {},
	".c": {}, ".h": {}, ".cc": {}, ".cpp": {}, ".cxx": {}, ".hpp": {},
	".hh": {}, ".hxx": {}, ".cs": {}, ".rb": {}, ".rake": {},
	".php": {}, ".phtml": {}, ".rs": {}, ".swift": {}, ".m": {}, ".mm": {},
	".sh": {}, ".bash": {}, ".zsh": {}, ".fish": {}, ".dash": {},
	".ps1": {}, ".psm1": {}, ".bat": {}, ".cmd": {}, ".sql": {},
	".dockerfile": {}, ".makefile": {}, ".mk": {}, ".gradle": {},
	".lua": {}, ".pl": {}, ".pm": {}, ".r": {}, ".dart": {},
	".ex": {}, ".exs": {}, ".erl": {}, ".hs": {}, ".clj": {}, ".cljs": {},
	".elm": {}, ".jl": {}, ".nim": {}, ".zig": {}, ".proto": {},
	".graphql": {}, ".gql": {}, ".tf": {}, ".hcl": {}, ".lock": {},
	".gitignore": {}, ".gitattributes": {}, ".dockerignore": {},
	".editorconfig": {}, ".bashrc": {}, ".zshrc": {}, ".profile": {},
	".vim": {}, ".vimrc": {}, ".envrc": {},
}

var binaryExtensions = map[string]struct{}{
	".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {}, ".webp": {}, ".bmp": {},
	".ico": {}, ".tiff": {}, ".tif": {}, ".heic": {}, ".heif": {}, ".avif": {},
	".mp3": {}, ".wav": {}, ".flac": {}, ".aac": {}, ".ogg": {}, ".oga": {},
	".m4a": {}, ".opus": {}, ".wma": {},
	".mp4": {}, ".mkv": {}, ".avi": {}, ".mov": {}, ".wmv": {}, ".flv": {},
	".webm": {}, ".m4v": {}, ".mpg": {}, ".mpeg": {}, ".ts": {},
	".zip": {}, ".gz": {}, ".gzip": {}, ".bz2": {}, ".xz": {}, ".7z": {},
	".rar": {}, ".tar": {}, ".tgz": {}, ".zst": {}, ".lz4": {},
	".pdf": {}, ".doc": {}, ".docx": {}, ".xls": {}, ".xlsx": {},
	".ppt": {}, ".pptx": {}, ".odt": {}, ".ods": {}, ".odp": {},
	".exe": {}, ".dll": {}, ".so": {}, ".dylib": {}, ".bin": {}, ".wasm": {},
	".class": {}, ".jar": {}, ".war": {}, ".ear": {}, ".pyc": {}, ".pyo": {},
	".db": {}, ".sqlite": {}, ".sqlite3": {}, ".mdb": {},
	".woff": {}, ".woff2": {}, ".ttf": {}, ".otf": {}, ".eot": {},
	".iso": {}, ".img": {}, ".dmg": {},
}

// contentTermsMatch reports whether any term occurs in a text-like file.
// Files are streamed in fixed-size buffers, so a multi-gigabyte text file is
// never read entirely into memory. A file whose metadata changes while it is
// being read is retried; the accepted answer comes from one open, stable read.
func contentTermsMatch(ctx context.Context, fsys afero.Fs, name string, info os.FileInfo, terms []string, caseSensitive bool) (bool, error) {
	if info == nil || info.IsDir() || hasSpecialMode(info.Mode()) {
		return false, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := fsys.Stat(name)
		if err != nil || resolved == nil {
			// Broken or out-of-scope symlinks are not content candidates.
			return false, nil
		}
		info = resolved
		if info.IsDir() || hasSpecialMode(info.Mode()) {
			return false, nil
		}
	}

	for attempt := 0; attempt < contentScanAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return false, context.Cause(ctx)
		}

		matched, stable, err := scanFileForTerms(ctx, fsys, name, terms, caseSensitive)
		if err != nil {
			return false, err
		}
		if stable {
			return matched, nil
		}
	}

	// A writer that keeps replacing the file faster than the retries can
	// observe is still not a reason to fail the whole search. Skip this one
	// changing file; the next search reconciles its final metadata again.
	return false, nil
}

func scanFileForTerms(ctx context.Context, fsys afero.Fs, name string, terms []string, caseSensitive bool) (bool, bool, error) {
	file, err := fsys.Open(name)
	if err != nil {
		return false, false, err
	}
	defer file.Close()

	before, err := file.Stat()
	if err != nil {
		return false, false, err
	}

	buffers := scanBufferPool.Get().(*scanBuffers)
	defer scanBufferPool.Put(buffers)
	readBuffer := buffers.read[:contentChunkSize]
	lowerBuffer := buffers.lower[:contentChunkSize]

	n, readErr := io.ReadFull(file, readBuffer[:contentSniffSize])
	sniff := readBuffer[:n]
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return false, false, readErr
	}

	if !isSearchableText(name, sniff) {
		// Binary files are intentionally not scanned as text. Their state does
		// not matter to the text matcher.
		return false, true, nil
	}

	matcher := newContentMatcher(terms, caseSensitive)
	if matcher.matchChunk(sniff, lowerBuffer) {
		after, statErr := file.Stat()
		if statErr != nil {
			return false, false, statErr
		}
		return true, sameFileState(before, after), nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return false, false, context.Cause(ctx)
		}

		n, err := file.Read(readBuffer)
		if n > 0 && matcher.matchChunk(readBuffer[:n], lowerBuffer) {
			after, statErr := file.Stat()
			if statErr != nil {
				return false, false, statErr
			}
			return true, sameFileState(before, after), nil
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, false, err
		}
	}

	after, err := file.Stat()
	if err != nil {
		return false, false, err
	}
	return false, sameFileState(before, after), nil
}

func isSearchableText(name string, head []byte) bool {
	ext := strings.ToLower(filepath.Ext(name))
	if _, ok := textExtensions[ext]; ok {
		return !hasBinaryControlByte(head)
	}
	if _, ok := binaryExtensions[ext]; ok {
		return false
	}

	if mimeType := strings.ToLower(mime.TypeByExtension(ext)); mimeType != "" {
		if isTextMIME(mimeType) {
			return !hasBinaryControlByte(head)
		}
		if isBinaryMIME(mimeType) {
			return false
		}
	}

	detected := strings.ToLower(http.DetectContentType(head))
	if isTextMIME(detected) {
		return true
	}
	if isBinaryMIME(detected) {
		return false
	}

	return looksLikeUTF8Text(head)
}

func isTextMIME(mimeType string) bool {
	switch {
	case strings.HasPrefix(mimeType, "text/"):
		return true
	case strings.Contains(mimeType, "json"),
		strings.Contains(mimeType, "xml"),
		strings.Contains(mimeType, "javascript"),
		strings.Contains(mimeType, "yaml"),
		strings.Contains(mimeType, "toml"),
		strings.Contains(mimeType, "x-sh"),
		strings.Contains(mimeType, "x-csh"),
		strings.Contains(mimeType, "x-perl"),
		strings.Contains(mimeType, "x-python"),
		strings.Contains(mimeType, "x-java"),
		strings.Contains(mimeType, "x-c++"),
		strings.Contains(mimeType, "x-csrc"),
		strings.Contains(mimeType, "x-chdr"):
		return true
	default:
		return false
	}
}

func isBinaryMIME(mimeType string) bool {
	switch {
	case strings.HasPrefix(mimeType, "image/"),
		strings.HasPrefix(mimeType, "audio/"),
		strings.HasPrefix(mimeType, "video/"),
		strings.HasPrefix(mimeType, "font/"),
		strings.HasPrefix(mimeType, "application/font"),
		strings.Contains(mimeType, "zip"),
		strings.Contains(mimeType, "compressed"),
		strings.Contains(mimeType, "archive"),
		strings.Contains(mimeType, "pdf"),
		strings.Contains(mimeType, "msword"),
		strings.Contains(mimeType, "openxmlformats"),
		strings.Contains(mimeType, "octet-stream"),
		strings.Contains(mimeType, "executable"),
		strings.Contains(mimeType, "wasm"),
		strings.Contains(mimeType, "java"):
		return true
	default:
		return false
	}
}

func hasBinaryControlByte(head []byte) bool {
	for _, b := range head {
		if b == 0 {
			return true
		}
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' {
			return true
		}
	}
	return false
}

func looksLikeUTF8Text(head []byte) bool {
	if hasBinaryControlByte(head) {
		return false
	}
	if utf8.Valid(head) {
		return true
	}

	// A 512-byte sniff can end in the middle of a multibyte UTF-8 sequence.
	// Trim that incomplete suffix before deciding that an unknown extension is
	// text. An internal decoding error still makes the sample non-text.
	trimmed := head
	for len(trimmed) > 0 && !utf8.Valid(trimmed) {
		r, size := utf8.DecodeLastRune(trimmed)
		if r != utf8.RuneError || size != 1 {
			return false
		}
		trimmed = trimmed[:len(trimmed)-1]
	}
	return len(trimmed) > 0
}

func hasSpecialMode(mode os.FileMode) bool {
	return mode&(os.ModeNamedPipe|os.ModeSocket|os.ModeDevice) != 0
}

func sameFileState(before, after os.FileInfo) bool {
	if before == nil || after == nil {
		return false
	}
	return before.Size() == after.Size() &&
		before.Mode() == after.Mode() &&
		before.ModTime().Equal(after.ModTime())
}

type contentMatcher struct {
	needles   [][]byte
	maxNeedle int
	caseFold  bool
	carry     []byte
	boundary  []byte
}

func newContentMatcher(terms []string, caseSensitive bool) *contentMatcher {
	m := &contentMatcher{caseFold: !caseSensitive}
	for _, term := range terms {
		if !caseSensitive {
			term = strings.ToLower(term)
		}
		needle := []byte(term)
		m.needles = append(m.needles, needle)
		if len(needle) > m.maxNeedle {
			m.maxNeedle = len(needle)
		}
	}
	return m
}

// matchChunk feeds one stream chunk. A suffix shorter than the longest needle
// is retained so keywords cannot be missed when they cross a chunk boundary.
// foldBuffer is a reusable scratch buffer used for ASCII case folding.
func (m *contentMatcher) matchChunk(chunk, foldBuffer []byte) bool {
	data := chunk
	if m.caseFold {
		if len(foldBuffer) < len(chunk) {
			foldBuffer = make([]byte, len(chunk))
		}
		asciiToLower(foldBuffer[:len(chunk)], chunk)
		data = foldBuffer[:len(chunk)]
	}

	if m.containsNeedle(data) {
		return true
	}

	if len(m.carry) > 0 && len(chunk) > 0 {
		keep := m.maxNeedle - 1
		prefixLength := min(len(data), keep)
		needed := len(m.carry) + prefixLength
		if cap(m.boundary) < needed {
			m.boundary = make([]byte, 0, needed)
		}
		m.boundary = m.boundary[:0]
		m.boundary = append(m.boundary, m.carry...)
		m.boundary = append(m.boundary, data[:prefixLength]...)
		if m.containsNeedle(m.boundary) {
			return true
		}
	}

	m.updateCarry(data)
	return false
}

func (m *contentMatcher) containsNeedle(data []byte) bool {
	for _, needle := range m.needles {
		if bytes.Contains(data, needle) {
			return true
		}
	}
	return false
}

func (m *contentMatcher) updateCarry(data []byte) {
	keep := m.maxNeedle - 1
	if keep <= 0 {
		m.carry = nil
		return
	}

	start := 0
	if len(data) > keep {
		start = len(data) - keep
	}
	tail := data[start:]
	if cap(m.carry) < len(tail) {
		m.carry = make([]byte, len(tail))
	}
	m.carry = m.carry[:len(tail)]
	copy(m.carry, tail)
}

func asciiToLower(dst, src []byte) {
	for i, b := range src {
		if b >= 'A' && b <= 'Z' {
			dst[i] = b + ('a' - 'A')
		} else {
			dst[i] = b
		}
	}
}
