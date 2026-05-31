package sidecar

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kong/koda/internal/config"
)

func TestPluginServerEnv(t *testing.T) {
	plugins := []config.PluginConfig{
		{Name: "my-go.plugin", Type: "go"},
		{Name: "lua-thing", Type: "lua"}, // ignored
		{Name: "second", Type: "go"},
	}
	env := PluginServerEnv(plugins, "/kong/servroot", GoBinDir)

	if got := env["KONG_PLUGINSERVER_NAMES"]; got != "my-go.plugin,second" {
		t.Fatalf("NAMES = %q, want %q", got, "my-go.plugin,second")
	}

	// '-' and '.' normalize to '_' and the name uppercases.
	want := map[string]string{
		"KONG_PLUGINSERVER_MY_GO_PLUGIN_START_CMD": pluginServerStartCmd(GoBinDir+"/my-go.plugin", "/kong/servroot"),
		"KONG_PLUGINSERVER_MY_GO_PLUGIN_QUERY_CMD": pluginServerQueryCmd(GoBinDir+"/my-go.plugin", "/kong/servroot"),
		"KONG_PLUGINSERVER_MY_GO_PLUGIN_SOCKET":    "/kong/servroot/my-go.plugin.socket",
		"KONG_PLUGINSERVER_SECOND_START_CMD":       pluginServerStartCmd(GoBinDir+"/second", "/kong/servroot"),
		"KONG_PLUGINSERVER_SECOND_QUERY_CMD":       pluginServerQueryCmd(GoBinDir+"/second", "/kong/servroot"),
		"KONG_PLUGINSERVER_SECOND_SOCKET":          "/kong/servroot/second.socket",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}

	// No KONG_PLUGINS here — that is handled by config.AllPluginNames().
	if _, ok := env["KONG_PLUGIN_SERVER_NAMES"]; ok {
		t.Error("emitted the wrong (legacy) KONG_PLUGIN_SERVER_NAMES key")
	}
}

func TestPluginServerStartCmdRedirectsLogsToKongErrorLog(t *testing.T) {
	got := pluginServerStartCmd(GoBinDir+"/my-go.plugin", "/kong/servroot")
	for _, want := range []string{"/bin/sh -c", "/kong/servroot/logs/error.log", "/koda/logs/my-go.plugin.log", "tee -a", "2>&1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("start command %q missing %q", got, want)
		}
	}
}

func TestPluginServerLogPath(t *testing.T) {
	if got := PluginServerLogPath("my-go.plugin"); got != "/koda/logs/my-go.plugin.log" {
		t.Fatalf("PluginServerLogPath = %q, want %q", got, "/koda/logs/my-go.plugin.log")
	}
}

func TestPluginServerConfig(t *testing.T) {
	plugins := []config.PluginConfig{{Name: "my-go.plugin", Type: "go"}, {Name: "lua-thing", Type: "lua"}}
	conf := PluginServerConfig(plugins, "/kong/servroot", GoBinDir)
	want := map[string]string{
		"pluginserver_names":                  "my-go.plugin",
		"pluginserver_my_go_plugin_start_cmd": pluginServerStartCmd(GoBinDir+"/my-go.plugin", "/kong/servroot"),
		"pluginserver_my_go_plugin_query_cmd": pluginServerQueryCmd(GoBinDir+"/my-go.plugin", "/kong/servroot"),
		"pluginserver_my_go_plugin_socket":    "/kong/servroot/my-go.plugin.socket",
	}
	if !reflect.DeepEqual(conf, want) {
		t.Fatalf("PluginServerConfig = %#v, want %#v", conf, want)
	}
}

func TestPluginServerEnvNoGoPlugins(t *testing.T) {
	env := PluginServerEnv([]config.PluginConfig{{Name: "x", Type: "lua"}}, "/p", GoBinDir)
	if len(env) != 0 {
		t.Fatalf("expected empty env, got %v", env)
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
		{"no_directive", "module x\n", DefaultGoImage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "go.mod")
			if err := os.WriteFile(p, []byte(tc.content), 0644); err != nil {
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

func TestBuildArgsDefault(t *testing.T) {
	args := BuildArgs(config.PluginConfig{Name: "p", Type: "go"}, "arm64", "/out/p")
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

func TestBuildArgsOverride(t *testing.T) {
	args := BuildArgs(config.PluginConfig{Name: "p", Type: "go", BuildCmd: "make build"}, "amd64", "/out/p")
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

func TestValidateExternal(t *testing.T) {
	if err := ValidateExternal([]config.PluginConfig{{Name: "g", Type: "go"}}); err != nil {
		t.Errorf("go plugin should validate: %v", err)
	}
	err := ValidateExternal([]config.PluginConfig{{Name: "py", Type: "python"}})
	if err == nil || !strings.Contains(err.Error(), "python") {
		t.Errorf("expected python rejection, got %v", err)
	}
}

func TestSortedEnv(t *testing.T) {
	got := SortedEnv(map[string]string{"B": "2", "A": "1"})
	want := []string{"A=1", "B=2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SortedEnv = %v, want %v", got, want)
	}
}
