package assets

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// LocalMode controls how a LocalProvider materializes its tree. The mode is
// chosen by the resolver from the (path-set, ref-set) matrix:
//
//	path + ref → ModeSnapshot — `git archive <ref>` from path, frozen content
//	path only  → ModeLive     — walk worktree, apply selector, refresh each run
//	ref only   → ModeRemote   — codeload pull (OSS only); kong-ee errors fast
type LocalMode int

const (
	ModeSnapshot LocalMode = iota
	ModeLive
	ModeRemote
)

// String renders the mode for logs and meta files.
func (m LocalMode) String() string {
	switch m {
	case ModeLive:
		return "live"
	case ModeRemote:
		return "remote"
	default:
		return "snapshot"
	}
}

// Edition describes which Kong repo (kong vs kong-ee) a local provider works
// against. It only affects the codeload fallback (kong-ee is private, so
// remote mode is rejected) and the auto-detected sibling directory name. For
// snapshot/live modes the edition is informational.
type Edition int

const (
	EditionOSS Edition = iota
	EditionEnterprise
)

// Repo returns the canonical github repository name for this edition.
func (e Edition) Repo() string {
	if e == EditionEnterprise {
		return "kong-ee"
	}
	return "kong"
}

// LocalProvider materializes the `local` source. One Go type, three modes,
// chosen at construction time. Tests can swap the network/git seams below.
type LocalProvider struct {
	cache       *Cache
	kongVersion string
	edition     Edition
	mode        LocalMode
	ref         string
	path        string
	selector    Selector

	// archiveFetcher fetches a github codeload tarball for OSS remote mode.
	// Overridable for tests.
	archiveFetcher func(ctx context.Context, repo, ref string) (io.ReadCloser, error)
	// gitArchive runs `git archive` in path at ref. Overridable for tests.
	gitArchive func(ctx context.Context, repoDir, ref string) (io.ReadCloser, error)
	// liveTreeHash digests the worktree's filtered contents. Overridable for
	// tests that want to assert cache-hit behaviour.
	liveTreeHash func(root string, sel Selector) (string, error)
}

// NewLocalProvider builds a provider. Most callers should let the runtime's
// resolver pick the mode; constructing one directly is also fine for tests
// that want a specific code path.
func NewLocalProvider(cache *Cache, kongVersion string, edition Edition, mode LocalMode, ref, path string) *LocalProvider {
	return &LocalProvider{
		cache:          cache,
		kongVersion:    kongVersion,
		edition:        edition,
		mode:           mode,
		ref:            ref,
		path:           path,
		selector:       DefaultSelector(),
		archiveFetcher: fetchLocalRepoArchive,
		gitArchive:     runGitArchive,
		liveTreeHash:   hashTreeWithSelector,
	}
}

// Mode reports which mode this provider was constructed for. Exposed for
// diagnostics and tests.
func (p *LocalProvider) Mode() LocalMode { return p.mode }

// Describe returns the cache key. Mode is baked into Ref so cache slots don't
// alias between snapshot/live/remote.
func (p *LocalProvider) Describe() Descriptor {
	return Descriptor{Source: SourceLocal, KongVersion: p.kongVersion, Ref: p.cacheRef()}
}

// cacheRef returns the ref string used in the on-disk cache layout.
// For snapshot/remote modes that's the user-supplied git ref. For live mode
// we substitute a content hash of the filtered worktree so saving a file
// invalidates the previous cache slot automatically.
func (p *LocalProvider) cacheRef() string {
	switch p.mode {
	case ModeLive:
		// Live mode's content hash is computed lazily during Materialize. The
		// Describe()-time fallback uses only the source-path fingerprint so
		// cache inspection still groups entries by checkout.
		return liveRefPrefix(p.path)
	default:
		return p.mode.String() + "-" + p.ref
	}
}

// Materialize realises the tree on disk and returns the absolute cache dir.
func (p *LocalProvider) Materialize(ctx context.Context) (string, error) {
	switch p.mode {
	case ModeSnapshot:
		return p.materializeSnapshot(ctx)
	case ModeLive:
		return p.materializeLive()
	case ModeRemote:
		return p.materializeRemote(ctx)
	}
	return "", fmt.Errorf("unknown local mode %d", p.mode)
}

func (p *LocalProvider) materializeSnapshot(ctx context.Context) (string, error) {
	if p.ref == "" || p.path == "" {
		return "", fmt.Errorf("snapshot mode requires both a pinned local ref (assets: local@<ref>) and assets_path")
	}
	d := p.Describe()
	if p.cache.Has(d) {
		return p.cache.KongDir(d), nil
	}

	kongDir, err := p.cache.Prepare(d)
	if err != nil {
		return "", err
	}

	rc, err := p.gitArchive(ctx, p.path, p.ref)
	if err != nil {
		return "", fmt.Errorf("git archive %s@%s: %w", p.path, p.ref, err)
	}
	defer rc.Close()

	count, err := ExtractTar(tar.NewReader(rc), kongDir, StripPrefix(""), p.selector)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "", fmt.Errorf("git archive %s@%s produced no Kong source files (expected Makefile, bin/, spec/)",
			p.path, p.ref)
	}
	if err := p.cache.WriteMeta(d); err != nil {
		return "", err
	}
	return kongDir, nil
}

func (p *LocalProvider) materializeRemote(ctx context.Context) (string, error) {
	if p.ref == "" {
		return "", fmt.Errorf("remote mode requires a pinned local ref (assets: local@<ref>)")
	}
	if p.edition == EditionEnterprise {
		return "", fmt.Errorf("kong-ee assets require a local checkout (set assets_path or KODA_KONG_EE_SOURCE_DIR)")
	}

	d := p.Describe()
	if p.cache.Has(d) {
		return p.cache.KongDir(d), nil
	}

	kongDir, err := p.cache.Prepare(d)
	if err != nil {
		return "", err
	}

	rc, err := p.archiveFetcher(ctx, p.edition.Repo(), p.ref)
	if err != nil {
		return "", fmt.Errorf("fetching %s@%s: %w", p.edition.Repo(), p.ref, err)
	}
	defer rc.Close()

	gzr, err := gzip.NewReader(rc)
	if err != nil {
		return "", fmt.Errorf("opening codeload gzip stream: %w", err)
	}
	defer gzr.Close()

	count, err := ExtractTar(tar.NewReader(gzr), kongDir, StripWildcardRoot(""), p.selector)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "", fmt.Errorf("codeload archive %s@%s contained no Kong source files", p.edition.Repo(), p.ref)
	}
	if err := p.cache.WriteMeta(d); err != nil {
		return "", err
	}
	return kongDir, nil
}

// materializeLive walks the host worktree, runs it through the selector, and
// (re)populates a cache slot whose ref is the content hash of the filtered
// tree. Saving a file in the worktree changes the hash → next Materialize
// lands in a fresh slot → assets_volume.go's descriptor changes →
// the Docker assets volume is resynced before the next test run.
func (p *LocalProvider) materializeLive() (string, error) {
	if p.path == "" {
		return "", fmt.Errorf("live mode requires assets_path")
	}
	info, err := os.Stat(p.path)
	if err != nil {
		return "", fmt.Errorf("assets_path %q: %w", p.path, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("assets_path %q is not a directory", p.path)
	}
	// Pre-flight: refuse paths that obviously aren't a Kong checkout so users
	// don't silently mount a random tree.
	if _, err := os.Stat(filepath.Join(p.path, "spec")); err != nil {
		return "", fmt.Errorf("assets_path %q does not look like a Kong source tree (missing spec/)", p.path)
	}

	hash, err := p.liveTreeHash(p.path, p.selector)
	if err != nil {
		return "", fmt.Errorf("hashing %s: %w", p.path, err)
	}

	d := Descriptor{Source: SourceLocal, KongVersion: p.kongVersion, Ref: liveRef(p.path, hash)}
	if p.cache.Has(d) {
		// Already materialised at this content hash; bind that slot. The
		// volume sync is also a no-op because its descriptor key matches.
		return p.cache.KongDir(d), nil
	}

	// Evict prior live entries that point at the same path so the cache does
	// not grow unbounded as the user edits files. Different paths stay
	// independent (multiple projects can keep their own live slots).
	if err := p.pruneStaleLiveEntries(d); err != nil {
		return "", err
	}

	kongDir, err := p.cache.Prepare(d)
	if err != nil {
		return "", err
	}
	if err := copyTreeWithSelector(p.path, kongDir, p.selector); err != nil {
		return "", fmt.Errorf("copying %s into cache: %w", p.path, err)
	}
	if err := p.cache.WriteMeta(d); err != nil {
		return "", err
	}
	return kongDir, nil
}

// pruneStaleLiveEntries removes other "live-*" cache entries for the same
// (kongVersion, source) so the live mode keeps at most one slot per project
// at a time.
func (p *LocalProvider) pruneStaleLiveEntries(keep Descriptor) error {
	entries, err := p.cache.ListEntries()
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Descriptor.Source != SourceLocal {
			continue
		}
		if e.Descriptor.KongVersion != p.kongVersion {
			continue
		}
		if !strings.HasPrefix(e.Descriptor.Ref, liveRefPrefix(p.path)+"-") {
			continue
		}
		if e.Descriptor.Ref == keep.Ref {
			continue
		}
		if err := p.cache.Forget(e.Descriptor); err != nil {
			return err
		}
	}
	return nil
}

func liveRef(path, contentHash string) string {
	return liveRefPrefix(path) + "-" + contentHash
}

func liveRefPrefix(path string) string {
	return "live-" + pathFingerprint(path)
}

func pathFingerprint(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return hex.EncodeToString(sum[:6])
}

// hashTreeWithSelector walks root and digests (rel_path, size, mtime_ns) for
// every entry the selector keeps. The output is a stable hex hash that
// changes whenever any kept file changes content, mode, or layout.
func hashTreeWithSelector(root string, sel Selector) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if !sel.Keep(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%d\n", rel, info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

// copyTreeWithSelector copies a worktree subset into dst, respecting the
// selector. Regular files, directories, and symlinks are honoured.
func copyTreeWithSelector(src, dst string, sel Selector) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if !sel.Keep(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		switch {
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0700)
		case info.Mode()&os.ModeSymlink != 0:
			link, readErr := os.Readlink(path)
			if readErr != nil {
				return readErr
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			return copyRegularFile(path, target, info.Mode().Perm())
		}
	})
}

func copyRegularFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return nil
}

func fetchLocalRepoArchive(ctx context.Context, repo, ref string) (io.ReadCloser, error) {
	url := fmt.Sprintf("https://codeload.github.com/Kong/%s/tar.gz/%s", repo, ref)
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
		return nil, fmt.Errorf("download %s@%s: status %s", repo, ref, resp.Status)
	}
	return resp.Body, nil
}

// runGitArchive streams the raw tar produced by `git archive` so callers can
// extract it incrementally rather than buffering a full Kong checkout in
// memory (kong-ee is hundreds of MB).
//
// The `--` separator before ref prevents an attacker-controlled ref like
// `--upload-pack=…` from being interpreted as a git option.
func runGitArchive(ctx context.Context, repoDir, ref string) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, "git", "archive", "--format=tar", "--", ref)
	cmd.Dir = repoDir
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &gitArchiveStream{stdout: stdout, cmd: cmd, stderr: stderr}, nil
}

// gitArchiveStream couples the running git process to the stdout pipe so the
// child is reaped when the caller closes the reader.
type gitArchiveStream struct {
	stdout io.ReadCloser
	cmd    *exec.Cmd
	stderr *strings.Builder
}

func (g *gitArchiveStream) Read(p []byte) (int, error) { return g.stdout.Read(p) }

func (g *gitArchiveStream) Close() error {
	closeErr := g.stdout.Close()
	waitErr := g.cmd.Wait()
	if waitErr != nil {
		if exitErr, ok := waitErr.(*exec.ExitError); ok {
			return fmt.Errorf("%w: %s", exitErr, strings.TrimSpace(g.stderr.String()))
		}
		return waitErr
	}
	return closeErr
}
