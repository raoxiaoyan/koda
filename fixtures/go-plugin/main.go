// Package main is a minimal Kong Go plugin built with github.com/Kong/go-pdk.
// Koda compiles it into a standalone binary that Kong launches as an embedded
// plugin server (see internal/pluginserver and internal/runtime/pluginserver.go).
package main

import (
	"github.com/Kong/go-pdk"
	"github.com/Kong/go-pdk/server"
)

// Config is the per-plugin configuration declared in the route/service/plugin.
type Config struct {
	Message string `json:"message"`
}

// New returns a fresh, empty config instance for each plugin entity.
func New() interface{} {
	return &Config{}
}

// Version and Priority are read by Kong via the `-dump` query command.
var (
	Version  = "0.1.0"
	Priority = 1000
)

// Access runs in the access phase and terminates the request directly with a
// 200, stamping a response header so tests can assert the Go plugin executed
// without needing a live upstream.
func (conf Config) Access(kong *pdk.PDK) {
	msg := conf.Message
	if msg == "" {
		msg = "go-plugin"
	}
	kong.Response.Exit(200, []byte("ok from go-hello\n"), map[string][]string{
		"x-koda-go": {msg},
	})
}

func main() {
	server.StartServer(New, Version, Priority)
}
