package runtime

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/pluginserver"
)

func goEnv(plugins []config.PluginConfig, project string) *Environment {
	return &Environment{
		ns:      Namespace{Base: "koda-test"},
		cfg:     &config.ProjectConfig{Plugins: plugins},
		project: project,
	}
}

func TestGoPluginsFiltersType(t *testing.T) {
	e := goEnv([]config.PluginConfig{
		{Name: "a", Type: "go"},
		{Name: "b", Type: "lua"},
		{Name: "c", Type: "go"},
	}, "/proj")
	got := e.goPlugins()
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Fatalf("goPlugins = %+v, want a,c", got)
	}
}

func TestPluginSourceDir(t *testing.T) {
	e := goEnv(nil, "/proj")
	cases := map[string]struct{ path, want string }{
		"empty":    {"", "/proj"},
		"relative": {"sub/dir", "/proj/sub/dir"},
		"absolute": {"/abs/plugin", "/abs/plugin"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := e.pluginSourceDir(config.PluginConfig{Path: tc.path}); got != tc.want {
				t.Errorf("pluginSourceDir(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestTargetGoArch(t *testing.T) {
	// Explicit override wins.
	e := goEnv(nil, "/proj")
	e.cfg.Gateway.TargetArch = "amd64"
	if got := e.targetGoArch(); got != "amd64" {
		t.Errorf("override arch = %q, want amd64", got)
	}

	// Default mirrors the host's arch family.
	e2 := goEnv(nil, "/proj")
	want := "amd64"
	if runtime.GOARCH == "arm64" {
		want = "arm64"
	}
	if got := e2.targetGoArch(); got != want {
		t.Errorf("default arch = %q, want %q", got, want)
	}
}

func TestPluginServerMounts(t *testing.T) {
	// No Go plugins → no mount.
	if m := goEnv([]config.PluginConfig{{Name: "l", Type: "lua"}}, "/p").pluginServerMounts(); m != nil {
		t.Fatalf("expected no mounts, got %v", m)
	}

	e := goEnv([]config.PluginConfig{{Name: "g", Type: "go"}}, "/p")
	m := e.pluginServerMounts()
	if len(m) != 1 {
		t.Fatalf("expected 1 mount, got %d", len(m))
	}
	if m[0].Target != pluginserver.BinDir || !m[0].ReadOnly || m[0].Source != e.pluginServerVolumeName() {
		t.Fatalf("unexpected mount: %+v", m[0])
	}
}

func TestPluginLogMounts(t *testing.T) {
	if m := goEnv([]config.PluginConfig{{Name: "l", Type: "lua"}}, "/p").pluginLogMounts(); m != nil {
		t.Fatalf("expected no mounts, got %v", m)
	}

	e := goEnv([]config.PluginConfig{{Name: "g", Type: "go"}}, "/p")
	m := e.pluginLogMounts()
	if len(m) != 1 {
		t.Fatalf("expected 1 mount, got %d", len(m))
	}
	if m[0].Target != pluginserver.LogDir || m[0].Source != e.pluginLogVolumeName() {
		t.Fatalf("unexpected mount: %+v", m[0])
	}
}

func TestPluginServerDescriptorDetectsChanges(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module x\n\ngo 1.22\n")
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n")

	e := goEnv([]config.PluginConfig{{Name: "g", Type: "go", Path: dir}}, "/proj")
	plugins := e.goPlugins()

	d1, err := e.pluginServerDescriptor(plugins)
	if err != nil {
		t.Fatal(err)
	}
	// Same sources → same descriptor.
	d2, err := e.pluginServerDescriptor(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("descriptor not stable: %q vs %q", d1, d2)
	}

	// Changing a source file changes the descriptor.
	writeFile(t, filepath.Join(dir, "main.go"), "package main\nvar x = 1\n")
	d3, err := e.pluginServerDescriptor(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if d1 == d3 {
		t.Fatal("descriptor should change when sources change")
	}

	// Changing the target arch changes the descriptor.
	overrideArch := "amd64"
	if e.targetGoArch() == overrideArch {
		overrideArch = "arm64"
	}
	e.cfg.Gateway.TargetArch = overrideArch
	dArch, err := e.pluginServerDescriptor(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if dArch == d3 {
		t.Fatal("descriptor should change with target arch")
	}
}

func TestSeedPluginServerVolumeSuccess(t *testing.T) {
	var calls []string
	err := seedPluginServerVolume(context.Background(), "desc",
		func(context.Context) error { calls = append(calls, "remove"); return nil },
		func(_ context.Context, d string) error { calls = append(calls, "create:"+d); return nil },
		func(context.Context) error { calls = append(calls, "build"); return nil },
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"remove", "create:desc", "build"}
	if len(calls) != 3 || calls[0] != want[0] || calls[1] != want[1] || calls[2] != want[2] {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestSeedPluginServerVolumeBuildFailureRemovesVolume(t *testing.T) {
	removes := 0
	buildErr := errors.New("boom")
	err := seedPluginServerVolume(context.Background(), "desc",
		func(context.Context) error { removes++; return nil },
		func(context.Context, string) error { return nil },
		func(context.Context) error { return buildErr },
	)
	if !errors.Is(err, buildErr) {
		t.Fatalf("expected build error, got %v", err)
	}
	// One reset at the start + one cleanup after the failed build.
	if removes != 2 {
		t.Fatalf("expected 2 remove calls (reset + cleanup), got %d", removes)
	}
}

func TestTarSourceTreePrefixesSrc(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n")
	if err := os.MkdirAll(filepath.Join(dir, "internal"), 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "internal", "h.go"), "package internal\n")

	archive, err := tarSourceTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()

	entries := map[string]byte{}
	tr := tar.NewReader(archive)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name] = hdr.Typeflag
	}
	if entries["src/main.go"] != tar.TypeReg {
		t.Errorf("expected src/main.go, entries=%v", entries)
	}
	if entries["src/internal/h.go"] != tar.TypeReg {
		t.Errorf("expected src/internal/h.go, entries=%v", entries)
	}
	for name := range entries {
		if name[:4] != "src/" {
			t.Errorf("entry %q is not under src/", name)
		}
	}
}

func TestSanitizeDockerLog(t *testing.T) {
	// Simulate a multiplexed frame header (8 control bytes) before text.
	raw := append([]byte{1, 0, 0, 0, 0, 0, 0, 10}, []byte("build failed\n")...)
	got := sanitizeDockerLog(raw)
	if got != "build failed\n" {
		t.Errorf("sanitizeDockerLog = %q, want %q", got, "build failed\n")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
