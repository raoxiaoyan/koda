package pluginserver

import (
	"fmt"
	"path"
	"strings"
)

// BinDir is the directory inside the Kong container where Koda mounts plugin
// server artifacts that Kong executes.
const BinDir = "/koda/pluginservers"

// LogDir is the directory inside the Kong container where Koda mounts
// persistent plugin server stdout/stderr logs.
const LogDir = "/koda/logs"

// Spec describes one plugin server instance that Kong can launch.
type Spec struct {
	Name     string
	StartCmd string
	QueryCmd string
	Socket   string
}

// EnvFromSpecs returns the KONG_PLUGINSERVER_* environment variables for the
// provided plugin server specs.
func EnvFromSpecs(specs []Spec) map[string]string {
	env := map[string]string{}
	var names []string
	for _, spec := range specs {
		names = append(names, spec.Name)
		key := envKey(spec.Name)
		env[fmt.Sprintf("KONG_PLUGINSERVER_%s_START_CMD", key)] = spec.StartCmd
		env[fmt.Sprintf("KONG_PLUGINSERVER_%s_QUERY_CMD", key)] = spec.QueryCmd
		env[fmt.Sprintf("KONG_PLUGINSERVER_%s_SOCKET", key)] = spec.Socket
	}
	if len(names) > 0 {
		env["KONG_PLUGINSERVER_NAMES"] = strings.Join(names, ",")
	}
	return env
}

// ConfigFromSpecs returns kong.conf pluginserver_* values for the provided
// plugin server specs.
func ConfigFromSpecs(specs []Spec) map[string]string {
	conf := map[string]string{}
	var names []string
	for _, spec := range specs {
		names = append(names, spec.Name)
		key := strings.ToLower(envKey(spec.Name))
		conf[fmt.Sprintf("pluginserver_%s_start_cmd", key)] = spec.StartCmd
		conf[fmt.Sprintf("pluginserver_%s_query_cmd", key)] = spec.QueryCmd
		conf[fmt.Sprintf("pluginserver_%s_socket", key)] = spec.Socket
	}
	if len(names) > 0 {
		conf["pluginserver_names"] = strings.Join(names, ",")
	}
	return conf
}

// LogPath returns the persistent plugin server log path inside the Kong
// container.
func LogPath(name string) string {
	return path.Join(LogDir, name+".log")
}

func envKey(name string) string {
	var b strings.Builder
	for _, c := range name {
		switch {
		case c == '-' || c == '.':
			b.WriteByte('_')
		case c >= 'a' && c <= 'z':
			b.WriteRune(c - 32)
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}
