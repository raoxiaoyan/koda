package runtime

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/mount"
	"github.com/docker/go-connections/nat"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

func TestResolveCustomMountSourceUsesProjectPathForPWD(t *testing.T) {
	projectPath := "/tmp/plugin"
	got := resolveCustomMountSource(projectPath, "${PWD}/spec/opa/fixtures/fixture.rego")
	want := filepath.Clean("/tmp/plugin/spec/opa/fixtures/fixture.rego")
	if got != want {
		t.Fatalf("unexpected mount source\nwant: %q\n got: %q", want, got)
	}
}

func TestCustomServicePortBindingsParsesComposeStyleSpec(t *testing.T) {
	exposed, bindings, err := customServicePortBindings([]string{"127.0.0.1::8181"})
	if err != nil {
		t.Fatalf("customServicePortBindings: %v", err)
	}

	port := nat.Port("8181/tcp")
	if _, ok := exposed[port]; !ok {
		t.Fatalf("expected exposed port %s", port)
	}
	if len(bindings[port]) != 1 {
		t.Fatalf("expected one port binding for %s, got %d", port, len(bindings[port]))
	}
	if bindings[port][0].HostIP != "127.0.0.1" {
		t.Fatalf("expected host IP 127.0.0.1, got %q", bindings[port][0].HostIP)
	}
	if bindings[port][0].HostPort != "" {
		t.Fatalf("expected random host port, got %q", bindings[port][0].HostPort)
	}
}

func TestCustomServiceMountsDefaultToBindAndProjectRelativePaths(t *testing.T) {
	env := &Environment{}
	service := config.CustomService{
		Name: "opa",
		Mounts: []config.ServiceMount{{
			Source:   "spec/opa/fixtures/fixture.rego",
			Target:   "/fixture.rego",
			ReadOnly: true,
		}},
	}

	mounts, err := env.customServiceMounts("/tmp/plugin", service)
	if err != nil {
		t.Fatalf("customServiceMounts: %v", err)
	}
	if len(mounts) != 1 {
		t.Fatalf("expected one mount, got %d", len(mounts))
	}
	if mounts[0].Type != mount.TypeBind {
		t.Fatalf("expected bind mount, got %q", mounts[0].Type)
	}
	if mounts[0].Source != filepath.Clean("/tmp/plugin/spec/opa/fixtures/fixture.rego") {
		t.Fatalf("unexpected source path %q", mounts[0].Source)
	}
	if mounts[0].Target != "/fixture.rego" {
		t.Fatalf("unexpected target path %q", mounts[0].Target)
	}
	if !mounts[0].ReadOnly {
		t.Fatal("expected mount to be read-only")
	}
}

func TestBuildKongEnvMirrorsLicenseIntoKongTestEnv(t *testing.T) {
	t.Setenv("KONG_LICENSE_DATA", `{"license":{"payload":"test"}}`)

	env := &Environment{
		cfg: &config.ProjectConfig{},
		kv:  &versions.KongVersion{},
	}

	got := map[string]string{}
	for _, entry := range env.buildKongEnv(nil) {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		got[key] = value
	}

	license := `{"license":{"payload":"test"}}`
	if got["KONG_LICENSE_DATA"] != license {
		t.Fatalf("expected KONG_LICENSE_DATA to be mirrored, got %q", got["KONG_LICENSE_DATA"])
	}
	if got["KONG_TEST_LICENSE_DATA"] != license {
		t.Fatalf("expected KONG_TEST_LICENSE_DATA to be mirrored, got %q", got["KONG_TEST_LICENSE_DATA"])
	}
}

func TestNormalizeBustedArgsRewritesProjectPaths(t *testing.T) {
	projectPath := "/tmp/plugin"
	args := []string{
		"--output=gtest",
		"spec/opa",
		"--helper=spec/opa/helpers.lua",
		"/tmp/plugin/spec/opa/03-spec.lua",
		"--filter=/opa/",
	}

	got := normalizeBustedArgs(projectPath, args)
	want := []string{
		"--output=gtest",
		"/custom-plugin/spec/opa",
		"--helper=/custom-plugin/spec/opa/helpers.lua",
		"/custom-plugin/spec/opa/03-spec.lua",
		"--filter=/opa/",
	}

	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unexpected normalized args\nwant: %q\n got: %q", want, got)
	}
}

func TestNormalizeBustedArgsKeepsNonProjectPaths(t *testing.T) {
	projectPath := "/tmp/plugin"
	args := []string{
		"--helper",
		"/custom-plugin/spec/helpers.lua",
		"../shared/spec.lua",
		"--tags=smoke",
	}

	got := normalizeBustedArgs(projectPath, args)
	want := []string{
		"--helper",
		"/custom-plugin/spec/helpers.lua",
		"../shared/spec.lua",
		"--tags=smoke",
	}

	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unexpected normalized args\nwant: %q\n got: %q", want, got)
	}
}

func TestShellJoinArgsQuotesSpecialCharacters(t *testing.T) {
	args := []string{"--filter=/opa/", "spec/opa/it's_spec.lua"}
	got := shellJoinArgs(args)
	want := `'--filter=/opa/' 'spec/opa/it'"'"'s_spec.lua'`
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}
