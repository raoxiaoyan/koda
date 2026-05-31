// Package sidecar holds the stateless helpers that drive Koda's external
// plugin-server support (Go today; Python/JS planned).
//
// Architecture note: a Go plugin built with github.com/Kong/go-pdk is NOT a
// separate sidecar container. The plugin compiles to a standalone Linux binary
// and Kong itself launches it via KONG_PLUGINSERVER_* env vars (start_cmd /
// query_cmd / socket); Kong opens a unix socket in its prefix and speaks
// MessagePack-RPC to the process. So Koda only needs to (1) build the binary
// for the container architecture, (2) deliver it into the Kong container, and
// (3) emit the env vars below. The Docker orchestration that builds and
// delivers the binary lives in internal/runtime/pluginserver.go; the pure,
// unit-testable bits live here.
package sidecar

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/kong/koda/internal/config"
)

// DefaultGoImage is used when a plugin's go.mod has no parseable `go` directive.
const DefaultGoImage = "golang:1.22"

// goDirectiveRe matches the `go 1.x` / `go 1.x.y` directive in a go.mod file.
var goDirectiveRe = regexp.MustCompile(`(?m)^\s*go\s+(\d+)\.(\d+)(?:\.\d+)?\s*$`)

// PluginServerEnv returns the KONG_PLUGINSERVER_* environment variables that
// make Kong launch each Go plugin's binary as an embedded plugin server.
//
//	binDir — directory inside the Kong container that holds the built binaries.
//	prefix — Kong prefix; the socket is created at <prefix>/<name>.socket.
//
// Non-Go plugins are ignored here (rejected earlier with a clear error).
func PluginServerEnv(plugins []config.PluginConfig, prefix, binDir string) map[string]string {
	env := map[string]string{}
	var names []string
	for _, p := range plugins {
		if p.Type != "go" {
			continue
		}
		names = append(names, p.Name)
		key := envKey(p.Name)
		bin := binDir + "/" + p.Name
		// go-pdk derives its listening socket as <-kong-prefix>/<name>.socket
		// (default /usr/local/kong). Pass -kong-prefix so the plugin listens on
		// exactly the socket Kong connects to (KONG_PLUGINSERVER_<N>_SOCKET).
		// Wrap the start command in a shell so plugin stdout/stderr lands in the
		// Kong error log that `koda tail` follows by default.
		env[fmt.Sprintf("KONG_PLUGINSERVER_%s_START_CMD", key)] = pluginServerStartCmd(bin, prefix)
		env[fmt.Sprintf("KONG_PLUGINSERVER_%s_QUERY_CMD", key)] = pluginServerQueryCmd(bin, prefix)
		env[fmt.Sprintf("KONG_PLUGINSERVER_%s_SOCKET", key)] = prefix + "/" + p.Name + ".socket"
	}
	if len(names) > 0 {
		env["KONG_PLUGINSERVER_NAMES"] = strings.Join(names, ",")
	}
	return env
}

// GoImageFromGoMod reads the `go` directive from goModPath and returns the
// matching golang Docker image (e.g. "golang:1.22"). It falls back to
// DefaultGoImage when the file is missing, unreadable, or has no directive.
func GoImageFromGoMod(goModPath string) string {
	data, err := os.ReadFile(goModPath)
	if err != nil {
		return DefaultGoImage
	}
	m := goDirectiveRe.FindSubmatch(data)
	if m == nil {
		return DefaultGoImage
	}
	return fmt.Sprintf("golang:%s.%s", m[1], m[2])
}

// BuildArgs returns the shell command (as ["sh", "-c", script]) that builds the
// plugin binary to outPath inside the golang build container.
//
// Default: a static cross-compile (CGO disabled) for linux/<goarch>, which lets
// the golang container run on the host's native platform without qemu. When
// p.BuildCmd is set it is used verbatim instead, with the target output path
// exported as $KODA_PLUGIN_OUTPUT and GOOS/GOARCH pre-set in the environment.
func BuildArgs(p config.PluginConfig, goarch, outPath string) []string {
	if strings.TrimSpace(p.BuildCmd) != "" {
		script := fmt.Sprintf(
			"export KODA_PLUGIN_OUTPUT=%s GOOS=linux GOARCH=%s CGO_ENABLED=0 && cd /src && %s",
			shellQuote(outPath), goarch, p.BuildCmd,
		)
		return []string{"sh", "-c", script}
	}
	script := fmt.Sprintf(
		"cd /src && CGO_ENABLED=0 GOOS=linux GOARCH=%s go build -o %s .",
		goarch, shellQuote(outPath),
	)
	return []string{"sh", "-c", script}
}

// PluginServerConfig returns the kong.conf-style plugin-server settings used by
// spec.helpers.start_kong during tests. Koda writes these into the temporary
// kong_tests.conf so specs do not need to hardcode pluginserver_* paths.
func PluginServerConfig(plugins []config.PluginConfig, prefix, binDir string) map[string]string {
	conf := map[string]string{}
	var names []string
	for _, p := range plugins {
		if p.Type != "go" {
			continue
		}
		names = append(names, p.Name)
		key := strings.ToLower(envKey(p.Name))
		bin := binDir + "/" + p.Name
		conf[fmt.Sprintf("pluginserver_%s_start_cmd", key)] = pluginServerStartCmd(bin, prefix)
		conf[fmt.Sprintf("pluginserver_%s_query_cmd", key)] = pluginServerQueryCmd(bin, prefix)
		conf[fmt.Sprintf("pluginserver_%s_socket", key)] = prefix + "/" + p.Name + ".socket"
	}
	if len(names) > 0 {
		conf["pluginserver_names"] = strings.Join(names, ",")
	}
	return conf
}

// ValidateExternal returns an error for external plugin types Koda cannot yet
// build. Only "go" is supported in Phase 3.
func ValidateExternal(plugins []config.PluginConfig) error {
	for _, p := range plugins {
		if p.Type == "go" {
			continue
		}
		return fmt.Errorf("plugin %q: type %q is not supported yet (Phase 3 currently supports Go plugins only)", p.Name, p.Type)
	}
	return nil
}

// GoBinDir is the directory inside the Kong container where Koda mounts the
// built plugin-server binaries (read-only).
const GoBinDir = "/koda/pluginservers"

// GoLogDir is the directory inside the Kong container where Koda mounts a
// persistent volume for Go plugin stdout/stderr logs.
const GoLogDir = "/koda/logs"

// SortedEnv returns env as deterministic "K=V" pairs (used by callers that
// need stable ordering, e.g. tests and logging).
func SortedEnv(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func PluginServerLogPath(name string) string {
	return path.Join(GoLogDir, name+".log")
}

func pluginServerStartCmd(bin, prefix string) string {
	name := path.Base(bin)
	errorLogPath := path.Join(prefix, "logs", "error.log")
	persistentLogPath := PluginServerLogPath(name)
	script := fmt.Sprintf("mkdir -p %s && exec %s -kong-prefix %s 2>&1 | tee -a %s %s >/dev/null",
		shellQuote(GoLogDir),
		shellQuote(bin),
		shellQuote(prefix),
		shellQuote(errorLogPath),
		shellQuote(persistentLogPath),
	)
	return "/bin/sh -c " + shellQuote(script)
}

func pluginServerQueryCmd(bin, prefix string) string {
	return bin + " -kong-prefix " + prefix + " -dump"
}

// envKey normalizes a plugin name into the token Kong expects inside
// KONG_PLUGINSERVER_<TOKEN>_* (uppercase, '-'/'.' → '_').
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

// shellQuote single-quotes a string for safe embedding in an sh -c script.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
