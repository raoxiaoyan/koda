package runtime

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/pluginserver"
)

func TestPluginServerSpecsSkipLuaAndPreserveOrder(t *testing.T) {
	e := goEnv([]config.PluginConfig{
		{Name: "my-go.plugin", Type: "go"},
		{Name: "lua-thing", Type: "lua"},
		{Name: "second", Type: "go"},
	}, "/proj")

	got := e.pluginServerSpecs()
	want := []pluginserver.Spec{
		{
			Name:     "my-go.plugin",
			StartCmd: pluginserver.GoStartCmd(pluginserver.BinDir+"/my-go.plugin", defaultKongPrefix),
			QueryCmd: pluginserver.GoQueryCmd(pluginserver.BinDir+"/my-go.plugin", defaultKongPrefix),
			Socket:   defaultKongPrefix + "/my-go.plugin.socket",
		},
		{
			Name:     "second",
			StartCmd: pluginserver.GoStartCmd(pluginserver.BinDir+"/second", defaultKongPrefix),
			QueryCmd: pluginserver.GoQueryCmd(pluginserver.BinDir+"/second", defaultKongPrefix),
			Socket:   defaultKongPrefix + "/second.socket",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pluginServerSpecs = %#v, want %#v", got, want)
	}
}

func TestPreparePluginServersRejectsUnsupportedType(t *testing.T) {
	e := goEnv([]config.PluginConfig{{Name: "py", Type: "python"}}, "/proj")
	err := e.preparePluginServers(context.Background())
	if err == nil || !strings.Contains(err.Error(), "python") {
		t.Fatalf("expected unsupported python error, got %v", err)
	}
}
