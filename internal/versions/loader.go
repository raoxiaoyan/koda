package versions

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Registry holds all known Kong versions loaded from versions/*.yaml
type Registry struct {
	versions map[string]*KongVersion // keyed by version string e.g. "3.7.1"
	sorted   []string                // sorted version strings, ascending
}

// LoadRegistry reads all *.yaml files from the given directory and builds a Registry.
// The versionsDir is typically the "versions/" directory at the project root.
func LoadRegistry(versionsDir string) (*Registry, error) {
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
		kv, err := loadOne(path)
		if err != nil {
			return nil, fmt.Errorf("loading %s: %w", path, err)
		}
		r.versions[kv.Version] = kv
		r.sorted = append(r.sorted, kv.Version)
	}

	sort.Slice(r.sorted, func(i, j int) bool {
		return compareSemver(r.sorted[i], r.sorted[j]) < 0
	})

	return r, nil
}

func loadOne(path string) (*KongVersion, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var kv KongVersion
	if err := yaml.Unmarshal(data, &kv); err != nil {
		return nil, err
	}
	if kv.Version == "" {
		return nil, fmt.Errorf("missing 'version' field in %s", path)
	}
	return &kv, nil
}

// Resolve turns a version specifier into a concrete KongVersion.
//
// Supported specifiers:
//   - "latest"      → newest known version
//   - "3.7.1"       → exact match
//   - "3.7.x"       → newest 3.7.* patch
//   - "3.x"         → newest 3.* minor+patch
func (r *Registry) Resolve(spec string) (*KongVersion, error) {
	if spec == "" || spec == "latest" {
		if len(r.sorted) == 0 {
			return nil, fmt.Errorf("no versions available in registry")
		}
		return r.versions[r.sorted[len(r.sorted)-1]], nil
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
