package runtime

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// mergeSpecFixturesDirs builds a host directory that unions kongFixturesDir
// (base) and pluginFixturesDir (overlay, wins on name conflict) by copying
// files. The result is bind-mounted at /kong/spec/fixtures so that:
//   - Kong framework certs (e.g. kong_clustering.crt) remain accessible, and
//   - Plugin-specific certs (e.g. client_example.com.crt) are also present.
//
// Symlinks cannot be used because Docker resolves them inside the container's
// filesystem namespace — host absolute paths in symlink targets are not found.
// File copies are used instead; cert files are small so this is fast.
//
// The directory path is keyed by the two source paths so it is stable across
// runs. The directory is recreated on every call to pick up added/removed
// entries.
func mergeSpecFixturesDirs(kongFixturesDir, pluginFixturesDir string) (string, error) {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(kongFixturesDir+"|"+pluginFixturesDir)))[:16]
	mergedDir := filepath.Join(os.TempDir(), "koda-spec-fixtures-"+key)

	if err := os.RemoveAll(mergedDir); err != nil {
		return "", fmt.Errorf("clearing merged fixtures dir: %w", err)
	}
	if err := os.MkdirAll(mergedDir, 0o755); err != nil {
		return "", fmt.Errorf("creating merged fixtures dir: %w", err)
	}

	// Base layer: kong framework fixtures.
	if info, err := os.Stat(kongFixturesDir); err == nil && info.IsDir() {
		if err := copyDirEntries(kongFixturesDir, mergedDir); err != nil {
			return "", fmt.Errorf("copying kong fixtures: %w", err)
		}
	}

	// Overlay: plugin fixtures take precedence on name conflict.
	if err := copyDirEntries(pluginFixturesDir, mergedDir); err != nil {
		return "", fmt.Errorf("copying plugin fixtures: %w", err)
	}

	return mergedDir, nil
}

// copyDirEntries recursively copies all entries from srcDir into dstDir.
// Existing entries in dstDir are removed first so the overlay wins.
// os.Stat (follows symlinks) is used for type detection — entry.IsDir() uses
// Lstat and returns false for symlinks-to-directories, which would cause
// io.Copy to fail when the directory is opened as a file.
func copyDirEntries(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		src := filepath.Join(srcDir, entry.Name())
		dst := filepath.Join(dstDir, entry.Name())

		info, err := os.Stat(src)
		if err != nil {
			continue // skip broken symlinks or unreadable entries
		}

		_ = os.RemoveAll(dst)
		if info.IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			if err := copyDirEntries(src, dst); err != nil {
				return err
			}
		} else {
			if err := copyFile(src, dst); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}
