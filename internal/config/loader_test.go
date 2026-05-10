package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsLegacyCustomServiceList(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
services:
  custom:
    - name: "opa"
      image: "openpolicyagent/opa:latest"
      mounts:
        - source: "spec/opa/fixture.rego"
          target: "/fixture.rego"
          read_only: true
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected legacy list syntax to fail")
	}
	if !strings.Contains(err.Error(), "services.custom list syntax is no longer supported") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadSupportsComposeLikeCustomServiceMap(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := "version: \"2.0\"\n" +
		"services:\n" +
		"  custom:\n" +
		"    ocspserver:\n" +
		"      hostname: \"ocspserver\"\n" +
		"      build: \"${KODA_PROJECT}/spec/fixtures/ocsp-responder-docker\"\n" +
		"      volumes:\n" +
		"        - \"${KODA_PROJECT}/spec/fixtures/ocsp-responder-docker/certificates:/data:ro\"\n" +
		"      restart: \"on-failure\"\n" +
		"      stop_signal: \"SIGKILL\"\n" +
		"      ports:\n" +
		"        - \"2560:2560\"\n" +
		"        - \"10080:10080\"\n" +
		"      networks:\n" +
		"        - \"${NETWORK_NAME}\"\n"
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, _, err := Load(projectDir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	rawService, ok := cfg.Services.CustomCompose["ocspserver"].(map[string]any)
	if !ok {
		t.Fatalf("expected raw compose service for ocspserver, got %#v", cfg.Services.CustomCompose)
	}
	if rawService["hostname"] != "ocspserver" {
		t.Fatalf("unexpected hostname %#v", rawService["hostname"])
	}
	if rawService["restart"] != "on-failure" {
		t.Fatalf("unexpected restart %#v", rawService["restart"])
	}
	if rawService["stop_signal"] != "SIGKILL" {
		t.Fatalf("unexpected stop_signal %#v", rawService["stop_signal"])
	}
	buildValue, ok := rawService["build"].(string)
	if !ok || buildValue != "${KODA_PROJECT}/spec/fixtures/ocsp-responder-docker" {
		t.Fatalf("unexpected build value %#v", rawService["build"])
	}
	ports, ok := rawService["ports"].([]any)
	if !ok || len(ports) != 2 {
		t.Fatalf("unexpected ports: %#v", rawService["ports"])
	}
	networks, ok := rawService["networks"].([]any)
	if !ok || len(networks) != 1 || networks[0] != "${NETWORK_NAME}" {
		t.Fatalf("unexpected networks: %#v", rawService["networks"])
	}
}

func TestLoadRejectsDirectServicesEntry(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(projectDir, "koda.yaml")
	configText := `version: "2.0"
services:
  postgres: false
  ocspserver:
    image: "nginx:alpine"
    environment:
      FOO: "bar"
`
	if err := os.WriteFile(configPath, []byte(configText), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, _, err := Load(projectDir)
	if err == nil {
		t.Fatal("expected direct services entry to fail")
	}
	if !strings.Contains(err.Error(), "define custom services under services.custom.<name>") {
		t.Fatalf("unexpected error: %v", err)
	}
}
