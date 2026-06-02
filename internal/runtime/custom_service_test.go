package runtime

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

func TestExpandCustomServiceValueUsesProjectPathForKodaProject(t *testing.T) {
	projectPath := "/tmp/plugin"
	got := expandCustomServiceValue(projectPath, nil, "${KODA_PROJECT}/spec/opa/fixtures/fixture.rego")
	want := filepath.Clean("/tmp/plugin/spec/opa/fixtures/fixture.rego")
	if got != want {
		t.Fatalf("unexpected expanded value\nwant: %q\n got: %q", want, got)
	}
}

func TestCustomComposeSpecInjectsNamespaceNetworkByDefault(t *testing.T) {
	namespaceBase := "koda-" + buildinfo.BuildSpec + "-6888bb17-ce-3.9.0"
	env := &Environment{
		ns: Namespace{Base: namespaceBase},
		cfg: &config.ProjectConfig{
			Services: config.ServicesConfig{
				CustomCompose: map[string]any{
					"ocspserver": map[string]any{
						"image": "busybox:1.36",
					},
				},
			},
		},
	}

	spec, err := customComposeSpec(env.ns, env.cfg.Services.CustomCompose, "/tmp/plugin")
	if err != nil {
		t.Fatalf("customComposeSpec: %v", err)
	}

	services, ok := spec["services"].(map[string]any)
	if !ok {
		t.Fatalf("expected services mapping, got %T", spec["services"])
	}
	service, ok := services["ocspserver"].(map[string]any)
	if !ok {
		t.Fatalf("expected ocspserver mapping, got %T", services["ocspserver"])
	}
	networks, ok := service["networks"].([]any)
	if !ok || len(networks) != 1 || networks[0] != namespaceBase {
		t.Fatalf("unexpected service networks: %#v", service["networks"])
	}

	networkDefs, ok := spec["networks"].(map[string]any)
	if !ok {
		t.Fatalf("expected top-level networks mapping, got %T", spec["networks"])
	}
	if _, ok := networkDefs[namespaceBase]; !ok {
		t.Fatalf("expected namespace network definition, got %#v", networkDefs)
	}
}

func TestComposeProjectNameSanitizesNamespace(t *testing.T) {
	namespaceBase := "koda-" + buildinfo.BuildSpec + "-6888bb17-ce-3.9.0"
	env := &Environment{ns: Namespace{Base: strings.ToUpper(namespaceBase)}}
	if got, want := composeProjectName(env.ns), strings.ReplaceAll(namespaceBase, ".", "-"); got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestCustomComposeSpecExpandsConfiguredNetworks(t *testing.T) {
	env := &Environment{
		ns: Namespace{Base: "koda-ns"},
		cfg: &config.ProjectConfig{
			Services: config.ServicesConfig{
				CustomCompose: map[string]any{
					"ocspserver": map[string]any{
						"image":    "busybox:1.36",
						"networks": []any{"${NETWORK_NAME}", "external-net"},
					},
				},
			},
		},
	}

	spec, err := customComposeSpec(env.ns, env.cfg.Services.CustomCompose, "/tmp/plugin")
	if err != nil {
		t.Fatalf("customComposeSpec: %v", err)
	}

	services := spec["services"].(map[string]any)
	service := services["ocspserver"].(map[string]any)
	networks := service["networks"].([]any)
	want := []any{"koda-ns", "external-net"}
	if strings.Join([]string{networks[0].(string), networks[1].(string)}, "\n") != strings.Join([]string{want[0].(string), want[1].(string)}, "\n") {
		t.Fatalf("unexpected networks: %#v", networks)
	}

	networkDefs := spec["networks"].(map[string]any)
	if _, ok := networkDefs["external-net"]; !ok {
		t.Fatalf("expected external network definition, got %#v", networkDefs)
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
