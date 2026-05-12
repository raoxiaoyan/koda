package assets

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
)

// DefaultPongoRef is the upstream branch koda materializes from when the user
// does not pin a ref explicitly. It is intentionally a moving target so the
// out-of-the-box experience picks up upstream fixes; users who need
// reproducibility should pin via koda.yaml assets.ref.
const DefaultPongoRef = "master"

// PongoProvider materializes assets from the upstream kong-pongo repository.
// It downloads a tarball at the configured ref and copies
// `kong-versions/<kongVersion>/kong/` into the cache.
type PongoProvider struct {
	cache       *Cache
	kongVersion string
	ref         string
	selector    Selector

	// fetcher is overridable for tests. The default fetches from codeload.
	fetcher func(ctx context.Context, ref string) (io.ReadCloser, error)
}

// NewPongoProvider builds a provider pinned to the given Kong version. ref may
// be empty to use DefaultPongoRef.
func NewPongoProvider(cache *Cache, kongVersion, ref string) *PongoProvider {
	if ref == "" {
		ref = DefaultPongoRef
	}
	return &PongoProvider{
		cache:       cache,
		kongVersion: kongVersion,
		ref:         ref,
		selector:    DefaultSelector(),
		fetcher:     fetchPongoArchive,
	}
}

// Describe returns the cache key for this provider.
func (p *PongoProvider) Describe() Descriptor {
	return Descriptor{Source: SourcePongo, KongVersion: p.kongVersion, Ref: p.ref}
}

// Materialize downloads the pongo archive (when not cached) and returns the
// host path that should be bind-mounted into /kong.
func (p *PongoProvider) Materialize(ctx context.Context) (string, error) {
	d := p.Describe()
	if p.cache.Has(d) {
		return p.cache.KongDir(d), nil
	}

	rc, err := p.fetcher(ctx, p.ref)
	if err != nil {
		return "", fmt.Errorf("fetching kong-pongo archive: %w", err)
	}
	defer rc.Close()

	gzr, err := gzip.NewReader(rc)
	if err != nil {
		return "", fmt.Errorf("opening kong-pongo gzip stream: %w", err)
	}
	defer gzr.Close()

	kongDir, err := p.cache.Prepare(d)
	if err != nil {
		return "", err
	}

	// Codeload tarballs use a "kong-pongo-<ref>/" top-level directory whose
	// exact name depends on whether the ref is a branch or a sha. Strip it
	// dynamically and accept only entries under kong-versions/<v>/kong/.
	mapper := StripWildcardRoot("kong-versions/" + p.kongVersion + "/kong/")
	count, err := ExtractTar(tar.NewReader(gzr), kongDir, mapper, p.selector)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "", fmt.Errorf("kong-pongo archive %s does not contain kong-versions/%s/kong/",
			p.ref, p.kongVersion)
	}

	if err := p.cache.WriteMeta(d); err != nil {
		return "", err
	}
	return kongDir, nil
}

func fetchPongoArchive(ctx context.Context, ref string) (io.ReadCloser, error) {
	url := fmt.Sprintf("https://codeload.github.com/Kong/kong-pongo/tar.gz/%s", ref)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("download kong-pongo %s: status %s", ref, resp.Status)
	}
	return resp.Body, nil
}
