package assets

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Mapper translates a raw tar entry name into a path relative to destDir.
// Returning (rel, true) keeps the entry; (_, false) skips it. Providers use
// this to drop wrappers like "kong-pongo-master/kong-versions/<v>/kong/" or
// "kong-master/" that github tarballs prepend, while ignoring everything that
// is not under the wanted subtree.
type Mapper func(name string) (rel string, ok bool)

// StripPrefix returns a Mapper that keeps entries whose normalized name starts
// with prefix and emits the path with prefix removed.
func StripPrefix(prefix string) Mapper {
	return func(name string) (string, bool) {
		name = Normalize(name)
		if prefix == "" {
			return name, true
		}
		if !strings.HasPrefix(name, prefix) {
			return "", false
		}
		rel := strings.TrimPrefix(name, prefix)
		return rel, rel != ""
	}
}

// StripWildcardRoot returns a Mapper that drops the first path segment
// (whatever it is, e.g. github's "kong-pongo-<ref>/" or "kong-<sha>/") and
// then keeps only entries whose remainder starts with innerPrefix.
//
// Use this when archive root is variable (codeload tarballs name the root
// after the requested ref) but the wanted subtree is known.
func StripWildcardRoot(innerPrefix string) Mapper {
	return func(name string) (string, bool) {
		name = Normalize(name)
		idx := strings.IndexByte(name, '/')
		if idx < 0 {
			return "", false
		}
		rest := name[idx+1:]
		if innerPrefix == "" {
			return rest, rest != ""
		}
		if !strings.HasPrefix(rest, innerPrefix) {
			return "", false
		}
		rel := strings.TrimPrefix(rest, innerPrefix)
		return rel, rel != ""
	}
}

// ExtractTar walks a tar stream, applies the Mapper to each entry, then keeps
// only the ones the Selector approves. destDir is assumed to exist. Returns
// the number of regular files written so callers can detect "archive did not
// contain anything matching" failures.
func ExtractTar(tr *tar.Reader, destDir string, mapper Mapper, sel Selector) (int, error) {
	if mapper == nil {
		mapper = StripPrefix("")
	}
	written := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return written, fmt.Errorf("reading tar entry: %w", err)
		}

		name, ok := mapper(hdr.Name)
		if !ok || name == "" {
			continue
		}
		if !sel.Keep(name) {
			continue
		}

		target := filepath.Join(destDir, filepath.FromSlash(name))

		// Defense against tar path traversal: reject any entry that resolves
		// outside destDir, catching "..", URL-encoded variants, and symlink tricks.
		if !strings.HasPrefix(filepath.Clean(target)+string(filepath.Separator),
			filepath.Clean(destDir)+string(filepath.Separator)) {
			continue
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)|0700); err != nil {
				return written, fmt.Errorf("mkdir %s: %w", target, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return written, fmt.Errorf("mkdir parent of %s: %w", target, err)
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)|0600)
			if err != nil {
				return written, fmt.Errorf("create %s: %w", target, err)
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return written, fmt.Errorf("write %s: %w", target, err)
			}
			if err := f.Close(); err != nil {
				return written, fmt.Errorf("close %s: %w", target, err)
			}
			written++
		case tar.TypeSymlink:
			// Defense against the classic tar symlink-traversal attack: even
			// when `target` is safe, a symlink pointing outside destDir lets a
			// later regular-file entry write through it. Reject absolute
			// targets and any relative target that resolves outside destDir.
			if !symlinkTargetSafe(target, hdr.Linkname, destDir) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return written, fmt.Errorf("mkdir parent of %s: %w", target, err)
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil && !os.IsExist(err) {
				return written, fmt.Errorf("symlink %s -> %s: %w", target, hdr.Linkname, err)
			}
			written++
		default:
			// Skip device/fifo/etc entries.
		}
	}
	return written, nil
}

// CopyTree mirrors srcDir → destDir, applying the selector. The selector
// receives paths relative to srcDir. Both must already exist. Returns the
// number of files written.
func CopyTree(srcDir, destDir string, sel Selector) (int, error) {
	written := 0
	srcDir = filepath.Clean(srcDir)
	err := filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if !sel.Keep(relSlash) {
			if info.IsDir() && !mayContainKept(relSlash) {
				return filepath.SkipDir
			}
			if info.IsDir() {
				return nil
			}
			return nil
		}
		target := filepath.Join(destDir, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode()|0700)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode()|0600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		written++
		return nil
	})
	return written, err
}

// symlinkTargetSafe reports whether writing `target` -> `linkname` keeps the
// resulting link inside destDir. Absolute targets are rejected outright;
// relative targets are resolved against the link's own directory.
func symlinkTargetSafe(target, linkname, destDir string) bool {
	if filepath.IsAbs(linkname) {
		return false
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(target), linkname))
	cleanDest := filepath.Clean(destDir)
	return resolved == cleanDest || strings.HasPrefix(resolved, cleanDest+string(filepath.Separator))
}

// mayContainKept returns true when a directory might still contain kept files.
// Used to short-circuit the walk on directories that obviously cannot match
// (e.g. ".git", "docs", "t").
func mayContainKept(rel string) bool {
	switch rel {
	case "Makefile", "bin", "spec", "spec-ee":
		return true
	}
	if strings.HasPrefix(rel, "bin/") || strings.HasPrefix(rel, "spec/") || strings.HasPrefix(rel, "spec-ee/") {
		return true
	}
	return false
}
