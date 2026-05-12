package assets

import "strings"

// Selector decides which paths inside an upstream source tree are kept when
// materializing into the cache. It is applied uniformly across providers so a
// `kong/` cache entry always has the same shape regardless of where it came
// from: `{Makefile, bin/, spec/, spec-ee/}`, minus Kong's own integration
// test directories that plugin developers do not need.
type Selector struct {
	// SkipNumberedSpecs drops `spec/<digit-prefixed>/` and
	// `spec-ee/<digit-prefixed>/`. Those directories hold Kong's own
	// integration tests, which are large and irrelevant when running plugin
	// tests against Kong's helpers.
	SkipNumberedSpecs bool

	// SkipKongAPITests drops `spec-ee/kong-api-tests/`, an unrelated EE
	// test suite that ships in the same tree.
	SkipKongAPITests bool
}

// DefaultSelector returns the production selector applied by every Provider.
func DefaultSelector() Selector {
	return Selector{
		SkipNumberedSpecs: true,
		SkipKongAPITests:  true,
	}
}

// Normalize trims a leading "./" and returns the canonical relative path used
// for selector decisions. Returns "" when the input cannot be normalized.
func Normalize(name string) string {
	name = strings.TrimPrefix(name, "./")
	name = strings.TrimPrefix(name, "/")
	return name
}

// Keep reports whether the given relative path (e.g. "spec/helpers.lua") should
// be written into the cache entry.
//
// Inputs are POSIX-style relative paths. Empty strings are rejected.
func (s Selector) Keep(rel string) bool {
	rel = Normalize(rel)
	if rel == "" {
		return false
	}
	if !isAssetRoot(rel) {
		return false
	}
	if s.SkipNumberedSpecs {
		if first, ok := firstSegmentUnder(rel, "spec/"); ok && startsWithDigit(first) {
			return false
		}
		if first, ok := firstSegmentUnder(rel, "spec-ee/"); ok && startsWithDigit(first) {
			return false
		}
	}
	if s.SkipKongAPITests {
		if first, ok := firstSegmentUnder(rel, "spec-ee/"); ok && first == "kong-api-tests" {
			return false
		}
	}
	return true
}

// isAssetRoot returns true when the path is rooted under one of the four
// retained top-level entries.
func isAssetRoot(name string) bool {
	switch {
	case name == "Makefile":
		return true
	case name == "bin", strings.HasPrefix(name, "bin/"):
		return true
	case name == "spec", strings.HasPrefix(name, "spec/"):
		return true
	case name == "spec-ee", strings.HasPrefix(name, "spec-ee/"):
		return true
	}
	return false
}

// firstSegmentUnder returns the first path component inside `prefix` for a
// path like `spec/01-unit/foo.lua` and prefix `spec/` → ("01-unit", true).
func firstSegmentUnder(name, prefix string) (string, bool) {
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(name, prefix)
	if rest == "" {
		return "", false
	}
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		return rest[:idx], true
	}
	return rest, true
}

func startsWithDigit(value string) bool {
	if value == "" {
		return false
	}
	c := value[0]
	return c >= '0' && c <= '9'
}
