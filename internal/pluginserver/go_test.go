package pluginserver

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kong/koda/internal/config"
)

func TestGoRegistrySpecsSkipLuaAndPreserveOrder(t *testing.T) {
	registry := NewRegistry(NewGoHandler(GoHost{}, "/kong/servroot"))
	plugins := []config.PluginConfig{
		{Name: "my-go.plugin", Type: "go"},
		{Name: "lua-thing", Type: "lua"},
		{Name: "second", Type: "go"},
	}
	got := registry.Specs(plugins)
	want := []Spec{
		{
			Name:     "my-go.plugin",
			StartCmd: GoStartCmd(BinDir+"/my-go.plugin", "/kong/servroot"),
			QueryCmd: GoQueryCmd(BinDir+"/my-go.plugin", "/kong/servroot"),
			Socket:   "/kong/servroot/my-go.plugin.socket",
		},
		{
			Name:     "second",
			StartCmd: GoStartCmd(BinDir+"/second", "/kong/servroot"),
			QueryCmd: GoQueryCmd(BinDir+"/second", "/kong/servroot"),
			Socket:   "/kong/servroot/second.socket",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Specs = %#v, want %#v", got, want)
	}
}

func TestGoStartCmdRedirectsLogs(t *testing.T) {
	got := GoStartCmd(BinDir+"/my-go.plugin", "/kong/servroot")
	for _, want := range []string{"/bin/sh -c", "/kong/servroot/logs/error.log", "/koda/logs/my-go.plugin.log", "tee -a", "2>&1", "status_file=$(mktemp)", "exit \"$status\""} {
		if !strings.Contains(got, want) {
			t.Fatalf("start command %q missing %q", got, want)
		}
	}
}

func TestGoImageFromGoMod(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"minor", "module x\n\ngo 1.21\n", "golang:1.21"},
		{"patch", "module x\n\ngo 1.22.3\n", "golang:1.22"},
		{"leading_ws", "module x\n\n  go 1.20  \n", "golang:1.20"},
		{"toolchain_only", "module x\n\ntoolchain go1.22.3\n", DefaultGoImage},
		{"go_and_toolchain", "module x\n\ngo 1.21\ntoolchain go1.22.3\n", "golang:1.21"},
		{"no_directive", "module x\n", DefaultGoImage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "go.mod")
			if err := os.WriteFile(p, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := GoImageFromGoMod(p); got != tc.want {
				t.Errorf("GoImageFromGoMod = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGoImageFromGoModMissingFile(t *testing.T) {
	if got := GoImageFromGoMod(filepath.Join(t.TempDir(), "absent")); got != DefaultGoImage {
		t.Errorf("missing go.mod = %q, want fallback %q", got, DefaultGoImage)
	}
}

func TestGoBuildArgsDefault(t *testing.T) {
	args := GoBuildArgs(config.PluginConfig{Name: "p", Type: "go"}, "arm64", "/out/p")
	if len(args) != 3 || args[0] != "sh" || args[1] != "-c" {
		t.Fatalf("unexpected arg shape: %v", args)
	}
	script := args[2]
	for _, want := range []string{"GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0", "go build -o '/out/p' .", "cd /src"} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q: %s", want, script)
		}
	}
}

func TestGoBuildArgsOverride(t *testing.T) {
	args := GoBuildArgs(config.PluginConfig{Name: "p", Type: "go", BuildCmd: "make build"}, "amd64", "/out/p")
	script := args[2]
	if !strings.Contains(script, "make build") {
		t.Errorf("override not used: %s", script)
	}
	for _, want := range []string{"KODA_PLUGIN_OUTPUT='/out/p'", "GOARCH=amd64", "GOOS=linux"} {
		if !strings.Contains(script, want) {
			t.Errorf("script missing %q: %s", want, script)
		}
	}
}

func TestPrepareRejectsUnsupportedType(t *testing.T) {
	registry := NewRegistry(NewGoHandler(GoHost{}, "/kong/servroot"))
	err := registry.Prepare(context.Background(), []config.PluginConfig{{Name: "py", Type: "python"}})
	if err == nil || !strings.Contains(err.Error(), "python") {
		t.Fatalf("expected unsupported python error, got %v", err)
	}
}
