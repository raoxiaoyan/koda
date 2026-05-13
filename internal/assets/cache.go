package assets

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"

	"github.com/kong/koda/internal/log"
)

// metaFile is the per-entry metadata file written alongside the materialized tree.
const metaFile = ".koda-meta.json"

// kongSubdir is the conventional subdirectory inside each cache entry that holds
// the materialized /kong tree. Bind mounts target this path.
const kongSubdir = "kong"

// Meta describes one cache entry on disk.
type Meta struct {
	Source      Source    `json:"source"`
	KongVersion string    `json:"kong_version"`
	Ref         string    `json:"ref"`
	CreatedAt   time.Time `json:"created_at"`
	SizeBytes   int64     `json:"size_bytes"`
}

// Entry is a single cache entry returned by ListEntries.
type Entry struct {
	Descriptor Descriptor
	Path       string // root directory (contains kong/ and .koda-meta.json)
	Meta       Meta
}

// Cache manages the on-disk layout under a single root directory.
//
// Layout:
//
//	<root>/<kong_version>/<source>/<ref>/
//	    kong/...
//	    .koda-meta.json
type Cache struct {
	root string
}

// NewCache returns a Cache rooted at the resolved system path. Override with
// the KODA_CACHE_DIR environment variable; otherwise it follows the XDG cache
// spec on Linux/macOS and %LOCALAPPDATA% on Windows.
func NewCache() (*Cache, error) {
	root, err := DefaultCacheRoot()
	if err != nil {
		return nil, err
	}
	return NewCacheAt(root), nil
}

// NewCacheAt returns a Cache rooted at an explicit directory. Used in tests.
func NewCacheAt(root string) *Cache {
	return &Cache{root: root}
}

// Root returns the cache root directory. The directory may not yet exist.
func (c *Cache) Root() string {
	return c.root
}

// DefaultCacheRoot resolves the platform-appropriate cache directory.
func DefaultCacheRoot() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("KODA_CACHE_DIR")); explicit != "" {
		abs, err := absPathFromEnv("KODA_CACHE_DIR", explicit)
		if err != nil {
			return "", err
		}
		return filepath.Join(abs, "assets"), nil
	}

	if goruntime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			abs, err := absPathFromEnv("LOCALAPPDATA", base)
			if err != nil {
				return "", err
			}
			return filepath.Join(abs, "koda", "assets"), nil
		}
	}

	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		abs, err := absPathFromEnv("XDG_CACHE_HOME", xdg)
		if err != nil {
			return "", err
		}
		return filepath.Join(abs, "koda", "assets"), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving user home dir: %w", err)
	}
	return filepath.Join(home, ".cache", "koda", "assets"), nil
}

func absPathFromEnv(name, value string) (string, error) {
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolving %s=%q: %w", name, value, err)
	}
	return abs, nil
}

// EntryDir returns the directory where an entry for the given descriptor lives.
// The directory is not created.
func (c *Cache) EntryDir(d Descriptor) string {
	return filepath.Join(c.root, sanitize(d.KongVersion), sanitize(string(d.Source)), sanitize(refOrDefault(d.Ref)))
}

// KongDir returns the /kong subdirectory of an entry — the path that should be
// bind-mounted into the container.
func (c *Cache) KongDir(d Descriptor) string {
	return filepath.Join(c.EntryDir(d), kongSubdir)
}

// MetaPath returns the metadata file path for an entry.
func (c *Cache) MetaPath(d Descriptor) string {
	return filepath.Join(c.EntryDir(d), metaFile)
}

// Has reports whether an entry already exists in the cache (both the kong/
// subdirectory and a parseable meta file).
func (c *Cache) Has(d Descriptor) bool {
	if info, err := os.Stat(c.KongDir(d)); err != nil || !info.IsDir() {
		return false
	}
	if _, err := os.Stat(c.MetaPath(d)); err != nil {
		return false
	}
	return true
}

// Forget removes the on-disk entry for a single descriptor. It is a no-op
// when the entry does not exist. Use it to implement --refresh-assets: the
// next Materialize call will repopulate the cache from upstream.
func (c *Cache) Forget(d Descriptor) error {
	dir := c.EntryDir(d)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("evicting cache entry %s: %w", dir, err)
	}
	c.pruneAncestors([]string{filepath.Dir(dir)})
	return nil
}

// Prepare creates a fresh empty entry directory (removing any previous content)
// and returns the absolute path to the kong/ subdirectory. Callers populate
// that directory and then call WriteMeta on success.
func (c *Cache) Prepare(d Descriptor) (string, error) {
	dir := c.EntryDir(d)
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("clearing cache entry %s: %w", dir, err)
	}
	kongDir := filepath.Join(dir, kongSubdir)
	if err := os.MkdirAll(kongDir, 0755); err != nil {
		return "", fmt.Errorf("creating cache entry %s: %w", kongDir, err)
	}
	return kongDir, nil
}

// WriteMeta finalises an entry by writing the metadata file. Size is computed
// by walking the kong/ subdirectory.
func (c *Cache) WriteMeta(d Descriptor) error {
	kongDir := c.KongDir(d)
	size, err := dirSize(kongDir)
	if err != nil {
		return err
	}

	meta := Meta{
		Source:      d.Source,
		KongVersion: d.KongVersion,
		Ref:         d.Ref,
		CreatedAt:   time.Now().UTC(),
		SizeBytes:   size,
	}
	contents, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding cache meta: %w", err)
	}
	contents = append(contents, '\n')
	if err := os.WriteFile(c.MetaPath(d), contents, 0644); err != nil {
		return fmt.Errorf("writing cache meta %s: %w", c.MetaPath(d), err)
	}
	return nil
}

// ListEntries walks the cache root and returns one Entry per parseable meta
// file. Entries are sorted by (KongVersion, Source, Ref).
func (c *Cache) ListEntries() ([]Entry, error) {
	if _, err := os.Stat(c.root); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat cache root %s: %w", c.root, err)
	}

	var entries []Entry
	err := filepath.WalkDir(c.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// Tolerate transient walk errors on unrelated directories, but
			// surface them under --verbose so cache corruption is debuggable.
			log.Debugf("cache walk error at %s: %v", path, err)
			return nil
		}
		if d.IsDir() || d.Name() != metaFile {
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			log.Debugf("cache: cannot read meta %s: %v", path, err)
			return nil
		}
		var meta Meta
		if err := json.Unmarshal(contents, &meta); err != nil {
			log.Debugf("cache: cannot parse meta %s: %v", path, err)
			return nil
		}
		entries = append(entries, Entry{
			Descriptor: Descriptor{
				Source:      meta.Source,
				KongVersion: meta.KongVersion,
				Ref:         meta.Ref,
			},
			Path: filepath.Dir(path),
			Meta: meta,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i].Descriptor, entries[j].Descriptor
		if a.KongVersion != b.KongVersion {
			return a.KongVersion < b.KongVersion
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Ref < b.Ref
	})
	return entries, nil
}

// Filter narrows ListEntries / ClearEntries by Kong version and source.
// A zero-valued Filter matches every entry.
type Filter struct {
	KongVersion string
	Source      Source
}

// Matches reports whether the descriptor satisfies the filter.
func (f Filter) Matches(d Descriptor) bool {
	if f.KongVersion != "" && f.KongVersion != d.KongVersion {
		return false
	}
	if f.Source != "" && f.Source != d.Source {
		return false
	}
	return true
}

// IsEmpty reports whether no filter conditions are set.
func (f Filter) IsEmpty() bool {
	return f.KongVersion == "" && f.Source == ""
}

// ClearEntries removes every cache entry matching the filter and returns the
// list of removed entries.
func (c *Cache) ClearEntries(filter Filter) ([]Entry, error) {
	entries, err := c.ListEntries()
	if err != nil {
		return nil, err
	}
	var removed []Entry
	var removedParents []string
	for _, e := range entries {
		if !filter.Matches(e.Descriptor) {
			continue
		}
		if err := os.RemoveAll(e.Path); err != nil {
			return removed, fmt.Errorf("removing %s: %w", e.Path, err)
		}
		removed = append(removed, e)
		removedParents = append(removedParents, filepath.Dir(e.Path))
	}
	c.pruneAncestors(removedParents)
	return removed, nil
}

// pruneAncestors walks upward from each directory toward the cache root,
// removing every empty directory along the way. It stops at the cache root and
// at any non-empty directory. Other cache entries are untouched.
func (c *Cache) pruneAncestors(starts []string) {
	cleaned, err := filepath.Abs(c.root)
	if err != nil {
		return
	}
	seen := make(map[string]struct{}, len(starts)*3)
	for _, start := range starts {
		dir, err := filepath.Abs(start)
		if err != nil {
			continue
		}
		for dir != cleaned && strings.HasPrefix(dir, cleaned+string(filepath.Separator)) {
			if _, ok := seen[dir]; ok {
				break
			}
			seen[dir] = struct{}{}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) > 0 {
				break
			}
			if err := os.Remove(dir); err != nil {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
}

func dirSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

func refOrDefault(ref string) string {
	if ref == "" {
		return "default"
	}
	return ref
}
