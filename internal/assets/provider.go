// Package assets materializes Kong test-assets (the /kong/{Makefile,bin,spec,spec-ee}
// tree) into a host-side cache directory so containers can bind-mount it at runtime.
//
// koda historically baked the spec tree into an intermediate `kong/kong-test-assets:<v>`
// image via a multi-stage Docker build. This package replaces that path: each Provider
// produces a directory on the host that callers can mount into `/kong` directly.
package assets

import (
	"context"
	"fmt"
)

// Source identifies where a Provider draws assets from.
type Source string

const (
	// SourceRegistry pulls kong/kong-test-assets:<version> from a Docker registry
	// and extracts /kong from the image into the cache.
	SourceRegistry Source = "registry"

	// SourcePongo downloads the kong-pongo repository archive at a pinned ref
	// and extracts kong-versions/<version>/kong/ into the cache.
	SourcePongo Source = "pongo"

	// SourceLocal materializes assets from a local Kong source checkout. The
	// precise mechanism — git archive snapshot, live worktree resync, or OSS
	// codeload fallback — is selected by the runtime based on whether `path`
	// and `ref` are set; see docs/design/assets-simplification.md.
	SourceLocal Source = "local"
)

// AllSources is the canonical, stable-ordered list of source values. Use it
// for validation messages and CLI help text so the public surface stays in one
// place.
var AllSources = []Source{SourceRegistry, SourcePongo, SourceLocal}

// IsValid reports whether the Source value matches a known kind.
func (s Source) IsValid() bool {
	switch s {
	case SourceRegistry, SourcePongo, SourceLocal:
		return true
	}
	return false
}

// Descriptor uniquely identifies a cached asset tree. It is the cache key.
type Descriptor struct {
	// Source is the kind of provider that produced this tree.
	Source Source

	// KongVersion is the Kong release the tree corresponds to (e.g. "3.9.0",
	// "3.9.1.0", "dev", "dev-ee"). Always present so cache entries are
	// per-version and can be cleared per-version.
	KongVersion string

	// Ref is a provider-specific identifier for the exact content (a git
	// commit, a tag, a content hash for SourceLocal live mode, or an empty string when the
	// source is implicitly versioned by KongVersion alone).
	Ref string
}

// Slug returns a stable, filesystem-safe identifier used in cache paths.
func (d Descriptor) Slug() string {
	ref := d.Ref
	if ref == "" {
		ref = "default"
	}
	return fmt.Sprintf("%s/%s/%s", sanitize(d.KongVersion), sanitize(string(d.Source)), sanitize(ref))
}

// String renders a human-readable summary.
func (d Descriptor) String() string {
	if d.Ref == "" {
		return fmt.Sprintf("%s@%s", d.Source, d.KongVersion)
	}
	return fmt.Sprintf("%s@%s#%s", d.Source, d.KongVersion, d.Ref)
}

// Provider materializes an asset tree into a host directory.
//
// Implementations must be idempotent: a second call with an unchanged Descriptor
// and warm cache should be a no-op aside from returning the same directory.
type Provider interface {
	// Describe returns the cache key for this provider invocation.
	Describe() Descriptor

	// Materialize ensures the asset tree exists in the cache and returns the
	// absolute path of the directory to bind-mount as /kong.
	//
	// On a cache hit, the call returns immediately. On a cache miss, the
	// provider fetches and extracts content. Implementations should leave a
	// .koda-meta.json file at the returned path describing the entry.
	Materialize(ctx context.Context) (dir string, err error)
}

// sanitize replaces filesystem-unfriendly characters with '-'.
func sanitize(value string) string {
	if value == "" {
		return "_"
	}
	out := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '.', c == '-', c == '_':
			out = append(out, c)
		default:
			out = append(out, '-')
		}
	}
	return string(out)
}
