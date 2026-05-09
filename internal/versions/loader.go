package versions

import (
	"fmt"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	kodaassets "github.com/kong/koda"
	"github.com/kong/koda/internal/buildinfo"
	"gopkg.in/yaml.v3"
)

var (
	embeddedDirOnce sync.Once
	embeddedDir     string
	embeddedDirErr  error
)

// Registry holds all known Kong versions loaded from versions/*.yaml
type Registry struct {
	versions map[string]*KongVersion // keyed by version string e.g. "3.7.1"
	sorted   []string                // sorted version strings, ascending
}

// LoadRegistry reads all *.yaml files from the given directory and builds a Registry.
// If versionsDir is empty, it falls back to the embedded versions/ directory.
func LoadRegistry(versionsDir string) (*Registry, error) {
	if versionsDir == "" {
		return loadRegistryFS(kodaassets.VersionsFS(), ".")
	}
	return loadRegistryDir(versionsDir)
}

// EnsureDir returns a filesystem path to a usable versions directory.
// When versionsDir is empty, it materializes the embedded versions/ tree into a cache directory.
func EnsureDir(versionsDir string) (string, error) {
	if versionsDir != "" {
		return versionsDir, nil
	}

	embeddedDirOnce.Do(func() {
		cacheRoot, err := os.UserCacheDir()
		if err != nil || cacheRoot == "" {
			cacheRoot = os.TempDir()
		}

		cacheKey := sanitizeCacheKey(buildinfo.Version)
		if buildinfo.Commit != "" {
			cacheKey += "-" + sanitizeCacheKey(buildinfo.Commit)
		}

		targetDir := filepath.Join(cacheRoot, "koda", "embedded-versions", cacheKey)
		if err := exportFS(kodaassets.VersionsFS(), ".", targetDir); err != nil {
			embeddedDirErr = err
			return
		}
		embeddedDir = targetDir
	})

	if embeddedDirErr != nil {
		return "", embeddedDirErr
	}
	return embeddedDir, nil
}

func loadRegistryDir(versionsDir string) (*Registry, error) {
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return nil, fmt.Errorf("cannot read versions directory %q: %w", versionsDir, err)
	}

	r := &Registry{versions: make(map[string]*KongVersion)}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		path := filepath.Join(versionsDir, entry.Name())
		kv, err := loadOneFile(path)
		if err != nil {
			return nil, fmt.Errorf("loading %s: %w", path, err)
		}
		r.versions[kv.Version] = kv
		r.sorted = append(r.sorted, kv.Version)
	}

	sortRegistry(r)
	return r, nil
}

func loadRegistryFS(fsys fs.FS, root string) (*Registry, error) {
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return nil, fmt.Errorf("cannot read embedded versions directory: %w", err)
	}

	r := &Registry{versions: make(map[string]*KongVersion)}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		path := entry.Name()
		if root != "." {
			path = pathpkg.Join(root, entry.Name())
		}
		kv, err := loadOneFS(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("loading %s: %w", path, err)
		}
		r.versions[kv.Version] = kv
		r.sorted = append(r.sorted, kv.Version)
	}

	sortRegistry(r)
	return r, nil
}

func loadOneFile(path string) (*KongVersion, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return unmarshalVersion(path, data)
}

func loadOneFS(fsys fs.FS, path string) (*KongVersion, error) {
	data, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, err
	}
	return unmarshalVersion(path, data)
}

func unmarshalVersion(path string, data []byte) (*KongVersion, error) {
	var kv KongVersion
	if err := yaml.Unmarshal(data, &kv); err != nil {
		return nil, err
	}
	if kv.Version == "" {
		return nil, fmt.Errorf("missing 'version' field in %s", path)
	}
	return &kv, nil
}

func sortRegistry(r *Registry) {
	sort.Slice(r.sorted, func(i, j int) bool {
		return compareSemver(r.sorted[i], r.sorted[j]) < 0
	})
}

func exportFS(fsys fs.FS, root, targetDir string) error {
	return fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if path == "." {
			return os.MkdirAll(targetDir, 0755)
		}

		dest := filepath.Join(targetDir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(dest, 0755)
		}

		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0644)
	})
}

func sanitizeCacheKey(value string) string {
	if value == "" {
		return "dev"
	}

	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			builder.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			builder.WriteRune(r)
		case r >= '0' && r <= '9':
			builder.WriteRune(r)
		case r == '.', r == '-', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteRune('_')
		}
	}

	if builder.Len() == 0 {
		return "dev"
	}
	return builder.String()
}

// Resolve turns a version specifier into a concrete KongVersion.
//
// Supported specifiers:
//   - "latest"      → newest known version
//   - "3.7.1"       → exact match
//   - "3.7.x"       → newest 3.7.* patch
//   - "3.x"         → newest 3.* minor+patch
//   - "dev"         → latest OSS development image with latest known release assets
//   - "dev-ee"      → latest EE development image with latest known release assets
func (r *Registry) Resolve(spec string) (*KongVersion, error) {
	if spec == "" || spec == "latest" {
		if len(r.sorted) == 0 {
			return nil, fmt.Errorf("no versions available in registry")
		}
		return r.versions[r.sorted[len(r.sorted)-1]], nil
	}

	if spec == DevelopmentVersionAlias || spec == DevelopmentEEVersionAlias {
		return r.resolveDevelopmentAlias(spec)
	}

	// Exact match first
	if kv, ok := r.versions[spec]; ok {
		return kv, nil
	}

	// Wildcard: "3.7.x" or "3.x"
	prefix := strings.TrimSuffix(spec, ".x")
	prefix = strings.TrimSuffix(prefix, ".x") // handle "3.x" → "3"

	var best string
	for _, v := range r.sorted {
		if strings.HasPrefix(v, prefix+".") || v == prefix {
			best = v
		}
	}
	if best != "" {
		return r.versions[best], nil
	}

	return nil, fmt.Errorf("no version matching %q found in registry (known: %s)",
		spec, strings.Join(r.sorted, ", "))
}

// ResolveForEdition turns a version specifier into a concrete KongVersion that
// has an image for the requested edition.
func (r *Registry) ResolveForEdition(spec, edition string) (*KongVersion, error) {
	if edition == "" {
		return r.Resolve(spec)
	}

	if spec == "" || spec == "latest" {
		return r.LatestForEdition(edition)
	}

	if spec == DevelopmentVersionAlias || spec == DevelopmentEEVersionAlias {
		kv, err := r.resolveDevelopmentAlias(spec)
		if err != nil {
			return nil, err
		}
		if !kv.HasImageForEdition(edition) {
			return nil, fmt.Errorf("no %s image configured for Kong %s", edition, kv.Version)
		}
		return kv, nil
	}

	if kv, ok := r.versions[spec]; ok {
		if !kv.HasImageForEdition(edition) {
			return nil, fmt.Errorf("no %s image configured for Kong %s", edition, kv.Version)
		}
		return kv, nil
	}

	prefix := strings.TrimSuffix(spec, ".x")
	prefix = strings.TrimSuffix(prefix, ".x")

	var best string
	for _, v := range r.sorted {
		kv := r.versions[v]
		if !kv.HasImageForEdition(edition) {
			continue
		}
		if strings.HasPrefix(v, prefix+".") || v == prefix {
			best = v
		}
	}
	if best != "" {
		return r.versions[best], nil
	}

	return nil, fmt.Errorf("no %s version matching %q found in registry (known: %s)",
		edition, spec, strings.Join(r.sorted, ", "))
}

// LatestForEdition returns the newest version that has an image for the requested edition.
func (r *Registry) LatestForEdition(edition string) (*KongVersion, error) {
	for i := len(r.sorted) - 1; i >= 0; i-- {
		kv := r.versions[r.sorted[i]]
		if kv.HasImageForEdition(edition) {
			return kv, nil
		}
	}
	return nil, fmt.Errorf("no versions available for edition %q", edition)
}

func (r *Registry) resolveDevelopmentAlias(alias string) (*KongVersion, error) {
	if len(r.sorted) == 0 {
		return nil, fmt.Errorf("no versions available in registry")
	}

	base := r.versions[r.sorted[len(r.sorted)-1]]
	clone := *base
	clone.Version = alias
	clone.AssetsVersion = base.Version

	switch alias {
	case DevelopmentVersionAlias:
		clone.Images.OSS.Repository = DevelopmentOSSRepository
		clone.Images.OSS.Tag = DevelopmentImageTag
		clone.Images.EE.Repository = ""
		clone.Images.EE.Tag = ""
		clone.Images.EE.Platforms = nil
	case DevelopmentEEVersionAlias:
		clone.Images.EE.Repository = DevelopmentEERepository
		clone.Images.EE.Tag = DevelopmentImageTag
		clone.Images.OSS.Repository = ""
		clone.Images.OSS.Tag = ""
		clone.Images.OSS.Platforms = nil
	}

	return &clone, nil
}

// All returns all versions in ascending semver order.
func (r *Registry) All() []*KongVersion {
	out := make([]*KongVersion, 0, len(r.sorted))
	for _, v := range r.sorted {
		out = append(out, r.versions[v])
	}
	return out
}

// InRange returns all versions where min <= v <= max (empty string = no bound).
func (r *Registry) InRange(min, max string) []*KongVersion {
	var out []*KongVersion
	for _, v := range r.sorted {
		if min != "" && compareSemver(v, min) < 0 {
			continue
		}
		if max != "" && compareSemver(v, max) > 0 {
			continue
		}
		out = append(out, r.versions[v])
	}
	return out
}

// compareSemver compares two version strings lexicographically by numeric parts.
// Returns -1, 0, or 1.
func compareSemver(a, b string) int {
	aParts := splitSemver(a)
	bParts := splitSemver(b)

	maxLen := len(aParts)
	if len(bParts) > maxLen {
		maxLen = len(bParts)
	}

	for i := 0; i < maxLen; i++ {
		var ap, bp int
		if i < len(aParts) {
			fmt.Sscanf(aParts[i], "%d", &ap)
		}
		if i < len(bParts) {
			fmt.Sscanf(bParts[i], "%d", &bp)
		}
		if ap < bp {
			return -1
		}
		if ap > bp {
			return 1
		}
	}
	return 0
}

func splitSemver(v string) []string {
	return strings.Split(v, ".")
}
