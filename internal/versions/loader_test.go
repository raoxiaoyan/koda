package versions

import "testing"

func TestResolveDevelopmentAlias(t *testing.T) {
	const releaseVersion = "9.9.9.9"
	const ossImageTag = "9.9.9"

	registry := &Registry{
		versions: map[string]*KongVersion{
			releaseVersion: {
				Version: releaseVersion,
				Images: struct {
					OSS struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"oss"`
					EE struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"enterprise"`
					Prebuilt struct {
						Repository string `yaml:"repository"`
						Tag        string `yaml:"tag"`
					} `yaml:"prebuilt"`
				}{},
			},
		},
		sorted: []string{releaseVersion},
	}
	registry.versions[releaseVersion].Images.OSS.Repository = "kong"
	registry.versions[releaseVersion].Images.OSS.Tag = ossImageTag
	registry.versions[releaseVersion].Images.EE.Repository = "kong/kong-gateway"
	registry.versions[releaseVersion].Images.EE.Tag = releaseVersion

	dev, err := registry.Resolve(DevelopmentVersionAlias)
	if err != nil {
		t.Fatalf("resolve dev: %v", err)
	}
	if dev.Version != DevelopmentVersionAlias {
		t.Fatalf("expected dev alias version, got %q", dev.Version)
	}
	if dev.AssetsRelease() != releaseVersion {
		t.Fatalf("expected release assets version, got %q", dev.AssetsRelease())
	}
	if got := dev.ImageRef("oss"); got != "kong/kong:master-ubuntu" {
		t.Fatalf("expected dev OSS image, got %q", got)
	}
	if dev.HasImageForEdition("enterprise") {
		t.Fatalf("expected dev alias to reject enterprise edition")
	}

	devEE, err := registry.Resolve(DevelopmentEEVersionAlias)
	if err != nil {
		t.Fatalf("resolve dev-ee: %v", err)
	}
	if devEE.Version != DevelopmentEEVersionAlias {
		t.Fatalf("expected dev-ee alias version, got %q", devEE.Version)
	}
	if devEE.AssetsRelease() != releaseVersion {
		t.Fatalf("expected release assets version, got %q", devEE.AssetsRelease())
	}
	if got := devEE.ImageRef("enterprise"); got != "kong/kong-gateway-dev:master-ubuntu" {
		t.Fatalf("expected dev-ee image, got %q", got)
	}
	if devEE.HasImageForEdition("oss") {
		t.Fatalf("expected dev-ee alias to reject oss edition")
	}
}

func TestAssetsReleasePrefersConfiguredAssetsVersion(t *testing.T) {
	kv := &KongVersion{
		Version:       "3.9.0",
		AssetsVersion: "3.9.1.0",
	}

	if got := kv.AssetsRelease(); got != "3.9.1.0" {
		t.Fatalf("expected assets release 3.9.1.0, got %q", got)
	}
}

func TestResolveForEditionPrefersMatchingEdition(t *testing.T) {
	registry := &Registry{
		versions: map[string]*KongVersion{
			"3.9.0": {
				Version: "3.9.0",
				Images: struct {
					OSS struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"oss"`
					EE struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"enterprise"`
					Prebuilt struct {
						Repository string `yaml:"repository"`
						Tag        string `yaml:"tag"`
					} `yaml:"prebuilt"`
				}{},
			},
			"3.9.1.0": {
				Version: "3.9.1.0",
				Images: struct {
					OSS struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"oss"`
					EE struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"enterprise"`
					Prebuilt struct {
						Repository string `yaml:"repository"`
						Tag        string `yaml:"tag"`
					} `yaml:"prebuilt"`
				}{},
			},
			"3.9.1.2": {
				Version: "3.9.1.2",
				Images: struct {
					OSS struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"oss"`
					EE struct {
						Repository string   `yaml:"repository"`
						Tag        string   `yaml:"tag"`
						Platforms  []string `yaml:"platforms"`
					} `yaml:"enterprise"`
					Prebuilt struct {
						Repository string `yaml:"repository"`
						Tag        string `yaml:"tag"`
					} `yaml:"prebuilt"`
				}{},
			},
		},
		sorted: []string{"3.9.0", "3.9.1.0", "3.9.1.2"},
	}
	registry.versions["3.9.0"].Images.OSS.Repository = "kong"
	registry.versions["3.9.0"].Images.OSS.Tag = "3.9.0"
	registry.versions["3.9.1.0"].Images.EE.Repository = "kong/kong-gateway"
	registry.versions["3.9.1.0"].Images.EE.Tag = "3.9.1.0"
	registry.versions["3.9.1.2"].Images.EE.Repository = "kong/kong-gateway"
	registry.versions["3.9.1.2"].Images.EE.Tag = "3.9.1.2"

	oss, err := registry.ResolveForEdition("3.9.x", "oss")
	if err != nil {
		t.Fatalf("resolve oss wildcard: %v", err)
	}
	if oss.Version != "3.9.0" {
		t.Fatalf("expected oss wildcard to resolve 3.9.0, got %q", oss.Version)
	}

	ee, err := registry.ResolveForEdition("3.9.x", "enterprise")
	if err != nil {
		t.Fatalf("resolve enterprise wildcard: %v", err)
	}
	if ee.Version != "3.9.1.2" {
		t.Fatalf("expected enterprise wildcard to resolve 3.9.1.2, got %q", ee.Version)
	}
}
