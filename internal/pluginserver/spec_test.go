package pluginserver

import (
	"reflect"
	"testing"
)

func TestEnvFromSpecs(t *testing.T) {
	specs := []Spec{{
		Name:     "my-go.plugin",
		StartCmd: "start-a",
		QueryCmd: "query-a",
		Socket:   "/kong/servroot/my-go.plugin.socket",
	}, {
		Name:     "second",
		StartCmd: "start-b",
		QueryCmd: "query-b",
		Socket:   "/kong/servroot/second.socket",
	}}

	env := EnvFromSpecs(specs)
	if got := env["KONG_PLUGINSERVER_NAMES"]; got != "my-go.plugin,second" {
		t.Fatalf("NAMES = %q, want %q", got, "my-go.plugin,second")
	}
	want := map[string]string{
		"KONG_PLUGINSERVER_MY_GO_PLUGIN_START_CMD": "start-a",
		"KONG_PLUGINSERVER_MY_GO_PLUGIN_QUERY_CMD": "query-a",
		"KONG_PLUGINSERVER_MY_GO_PLUGIN_SOCKET":    "/kong/servroot/my-go.plugin.socket",
		"KONG_PLUGINSERVER_SECOND_START_CMD":       "start-b",
		"KONG_PLUGINSERVER_SECOND_QUERY_CMD":       "query-b",
		"KONG_PLUGINSERVER_SECOND_SOCKET":          "/kong/servroot/second.socket",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if _, ok := env["KONG_PLUGIN_SERVER_NAMES"]; ok {
		t.Error("emitted the wrong legacy KONG_PLUGIN_SERVER_NAMES key")
	}
}

func TestConfigFromSpecs(t *testing.T) {
	specs := []Spec{{
		Name:     "my-go.plugin",
		StartCmd: "start-a",
		QueryCmd: "query-a",
		Socket:   "/kong/servroot/my-go.plugin.socket",
	}}
	got := ConfigFromSpecs(specs)
	want := map[string]string{
		"pluginserver_names":                  "my-go.plugin",
		"pluginserver_my_go_plugin_start_cmd": "start-a",
		"pluginserver_my_go_plugin_query_cmd": "query-a",
		"pluginserver_my_go_plugin_socket":    "/kong/servroot/my-go.plugin.socket",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigFromSpecs = %#v, want %#v", got, want)
	}
}

func TestLogPath(t *testing.T) {
	if got := LogPath("my-go.plugin"); got != "/koda/logs/my-go.plugin.log" {
		t.Fatalf("LogPath = %q, want %q", got, "/koda/logs/my-go.plugin.log")
	}
}
