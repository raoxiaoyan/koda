package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// ensureDockerfile finds the version-specific Dockerfile or exports the embedded one.
//
// Lookup order:
//  1. versions/{version}/Dockerfile.test - user customization for that version
//  2. internal/builder/Dockerfile.test   - shared customization in the koda source tree
//  3. If neither exists, export the embedded template to versions/{version}/Dockerfile.test
//     so users can customize it later per version.
//
// Returns the resolved file path, or "" to use the embedded Dockerfile without exporting it.
// ensureDockerfile returns the Dockerfile path to use.
//
// Resolution priority:
//  1. versions/{version}/Dockerfile.test - user customization for that version (highest)
//  2. embedded Dockerfile.test - the default version compiled into the binary
//
// When forceExport=true (used by 'koda build --force'), always export the current template to
// versions/{version}/Dockerfile.test, whether or not the file already exists.
// When developing koda locally, prefer internal/builder/Dockerfile.test;
// otherwise fall back to the embedded version compiled into the binary.
func (e *Environment) ensureDockerfile(forceExport bool) string {
	if e.versionsDir == "" {
		return ""
	}

	versionDockerfile := filepath.Join(e.versionsDir, e.kv.Version, "Dockerfile.test")
	versionDir := filepath.Join(e.versionsDir, e.kv.Version)
	templateDockerfile := filepath.Join(filepath.Dir(e.versionsDir), "internal", "builder", "Dockerfile.test")

	// Forced build export: refresh the template in the version directory.
	if forceExport {
		if err := os.MkdirAll(versionDir, 0755); err == nil {
			if err := builder.ExportDockerfile(versionDockerfile, e.baseImage(), templateDockerfile); err == nil {
				log.Infof("Exported Dockerfile → %s", versionDockerfile)
				log.Infof("Customize it for Kong %s if needed, then run 'koda build --force' again", e.kv.Version)
			} else {
				log.Warnf("Could not export Dockerfile: %v", err)
			}
		}
		return versionDockerfile
	}

	// Normal up: use the version-specific file if it already exists.
	if _, err := os.Stat(versionDockerfile); err == nil {
		log.Debugf("Dockerfile: %s", versionDockerfile)
		return versionDockerfile
	}

	// First up: export into the version directory so users know they can customize it.
	if err := os.MkdirAll(versionDir, 0755); err == nil {
		if err := builder.ExportDockerfile(versionDockerfile, e.baseImage(), templateDockerfile); err == nil {
			log.Infof("Exported Dockerfile → %s", versionDockerfile)
			log.Infof("You can customize it and run 'koda build --force' to apply changes")
			return versionDockerfile
		}
	}

	log.Debugf("Dockerfile: using embedded (could not write to %s)", versionDockerfile)
	return ""
}

// ResolveDockerfile returns the Dockerfile path to use for this Kong version.
// When forceExport is true, it refreshes versions/<version>/Dockerfile.test
// from the current template before returning it.
func (e *Environment) ResolveDockerfile(forceExport bool) string {
	return e.ensureDockerfile(forceExport)
}

// baseImage returns the pre-resolved effective Kong base image.
func (e *Environment) baseImage() string {
	return e.spec.BaseImage
}

// ResolveTestImage returns the local tag for the test image derived from the
// effective Kong base image. The test image is spec-agnostic — spec assets are
// bind-mounted at runtime, so a single tag covers every assets.use choice.
func (e *Environment) ResolveTestImage() string {
	if e.testImageRef == "" {
		e.testImageRef = builder.TestImageTag(e.spec.Edition, e.kv.Version)
	}
	return e.testImageRef
}

// kongImage returns the image to use for all Kong containers (migrations,
// tests, shell). Always the test image so busted is available.
func (e *Environment) kongImage() string {
	return e.ResolveTestImage()
}

// pullImage is a package-level helper so narrow executors can pull images
// without holding a full *Environment.
func pullImage(ctx context.Context, cli *dockerclient.Client, ref string) error {
	_, _, err := cli.ImageInspectWithRaw(ctx, ref)
	if err == nil {
		log.Debugf("Image %s found in local cache", ref)
		return nil
	}
	reader, err := cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return err
	}
	defer reader.Close()
	return log.StreamPullOutput(reader, ref)
}

func (e *Environment) pullImage(ctx context.Context, ref string) error {
	return pullImage(ctx, e.cli, ref)
}

// kongMountsFrom assembles the Docker mount list for a Kong test/shell container.
// It is a package-level function so narrow executors can build mounts without
// holding a full *Environment.
func kongMountsFrom(projectPath string, pluginReadOnly bool, assetsDir, assetsVolumeName, volumeName string, tr trust.TrustResolution) []mount.Mount {
	mounts := []mount.Mount{
		{
			Type:     mount.TypeBind,
			Source:   projectPath,
			Target:   "/custom-plugin",
			ReadOnly: pluginReadOnly,
		},
		// /kong-plugin is a pongo convention: some test spec files embed
		// absolute paths like "/kong-plugin/spec/fixtures/..." in nginx
		// config snippets (e.g. hybrid-mode proxy_ssl_certificate directives).
		// Mounting the plugin at both /custom-plugin and /kong-plugin keeps
		// those hardcoded paths working without modifying the spec files.
		{
			Type:     mount.TypeBind,
			Source:   projectPath,
			Target:   "/kong-plugin",
			ReadOnly: pluginReadOnly,
		},
		{
			Type:   mount.TypeVolume,
			Source: volumeName,
			Target: defaultKongPrefix,
		},
	}

	// Bind-mount the materialized assets tree at /kong so containers see
	// Makefile, bin/busted, spec/, and spec-ee/ regardless of how they were
	// fetched. The source cache stays on the host, but containers consume a
	// Docker-managed volume populated over the API so remote/VM daemons such as
	// Colima do not need direct access to the cache path.
	if assetsDir != "" {
		log.Debugf("Mounting test assets volume %s", assetsVolumeName)
		// The volume is writable so tests can create subdirectories such as
		// /kong/servroot-cp (hybrid mode) and /kong/servroot_mock (http_mock
		// helper). In pongo /kong was a live writable bind mount; keeping it
		// writable here preserves that behaviour. The assets sync descriptor is
		// stored separately and is not affected by test writes, so re-sync
		// triggers correctly when the upstream source changes.
		mounts = append(mounts, mount.Mount{
			Type:   mount.TypeVolume,
			Source: assetsVolumeName,
			Target: "/kong",
		})

		// Overlay the plugin's spec/fixtures into /kong/spec/fixtures so that
		// pongo-style nginx config paths ("/kong/servroot/../spec/fixtures/")
		// resolve correctly. In pongo the plugin lived at /kong; koda keeps it
		// at /custom-plugin, so without this overlay plugin cert files are
		// invisible to nginx.
		//
		// A plain shadow of /kong/spec/fixtures would remove Kong's own fixtures
		// (e.g. kong_clustering.crt needed by bin/busted). Instead, we build a
		// merged directory on the host that symlinks both sets of entries, then
		// bind-mount that merged view at /kong/spec/fixtures.
		if projectPath != "" {
			pluginFixtures := filepath.Join(projectPath, "spec", "fixtures")
			if info, err := os.Stat(pluginFixtures); err == nil && info.IsDir() {
				kongFixtures := filepath.Join(assetsDir, "spec", "fixtures")
				merged, mergeErr := mergeSpecFixturesDirs(kongFixtures, pluginFixtures)
				if mergeErr != nil {
					log.Warnf("Could not merge spec/fixtures, plugin certs may be missing: %v", mergeErr)
				} else {
					log.Debugf("Mounting merged spec/fixtures at /kong/spec/fixtures (%s + %s)", kongFixtures, pluginFixtures)
					mounts = append(mounts, mount.Mount{
						Type:   mount.TypeBind,
						Source: merged,
						Target: "/kong/spec/fixtures",
					})
				}
			}
		}
	} else {
		log.Debugf("Skipping /kong mount: assets directory not materialized yet")
	}

	// Mount custom CA certificate if provided.
	if tr.Run.Enabled {
		log.Debugf("Mounting custom CA certificate %s", tr.Run.HostPath)
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   tr.Run.HostPath,
			Target:   tr.Run.MountPath,
			ReadOnly: true,
		})
	}

	return mounts
}

func (e *Environment) kongMounts(projectPath string, pluginReadOnly bool) []mount.Mount {
	return kongMountsFrom(projectPath, pluginReadOnly, e.assetsDir, e.assetsVolumeName(), e.runtimeVolumeName(), e.trust)
}

// buildKongEnv assembles all KONG_* env vars for a Kong container.
// Priority: version defaults < user config < required DB config < sidecarEnv.
// Package-level so narrow executors can call it without a full *Environment.
func buildKongEnv(spec RuntimeSpec, kv *versions.KongVersion, tr trust.TrustResolution, sidecarEnv map[string]string) []string {
	env := map[string]string{}

	for k, v := range kv.Env.Defaults {
		env[k] = v
	}
	for k, v := range spec.KongEnvOverrides {
		env[k] = v
	}
	for k, v := range sidecarEnv {
		env[k] = v
	}

	env["KONG_DATABASE"] = "postgres"
	env["KONG_PG_HOST"] = "postgres"
	env["KONG_PG_PORT"] = "5432"
	env["KONG_PG_USER"] = "kong"
	env["KONG_PG_PASSWORD"] = "kong"
	env["KONG_PG_DATABASE"] = "kong"
	env["KONG_PREFIX"] = defaultKongPrefix
	env["KONG_TEST_PREFIX"] = defaultKongPrefix

	env["KONG_TEST_PG_HOST"] = env["KONG_PG_HOST"]
	env["KONG_TEST_PG_PORT"] = env["KONG_PG_PORT"]
	env["KONG_TEST_PG_USER"] = env["KONG_PG_USER"]
	env["KONG_TEST_PG_PASSWORD"] = env["KONG_PG_PASSWORD"]
	env["KONG_TEST_PG_DATABASE"] = env["KONG_PG_DATABASE"]

	if spec.Redis {
		env["KONG_SPEC_TEST_REDIS_HOST"] = "redis"
		env["KONG_SPEC_TEST_REDIS_PORT"] = "6379"
	}

	env["KONG_LUA_PACKAGE_PATH"] = strings.Join([]string{
		"/custom-plugin/?.lua",
		"/custom-plugin/?/init.lua",
		"/kong/?.lua", // Kong spec helpers: require "spec.helpers" → /kong/spec/helpers.lua
		"/kong/?/init.lua",
		"/usr/local/share/lua/5.1/?.lua",
		"/usr/local/share/lua/5.1/?/init.lua",
		"/usr/local/openresty/luajit/share/lua/5.1/?.lua",
		"/usr/local/openresty/luajit/share/lua/5.1/?/init.lua",
		";;",
	}, ";")

	if spec.KongPlugins != "" {
		env["KONG_PLUGINS"] = spec.KongPlugins
	}

	license := os.Getenv("KONG_LICENSE_DATA")
	if license != "" {
		log.Debugf("License: from env KONG_LICENSE_DATA (%d bytes)", len(license))
	}
	if license == "" && spec.LicenseData != "" {
		license = spec.LicenseData
		log.Debugf("License: from koda.yaml gateway.license_data (%d bytes)", len(license))
	}
	if license == "" && spec.LicensePath != "" {
		if data, err := os.ReadFile(spec.LicensePath); err == nil {
			license = strings.TrimSpace(string(data))
			log.Debugf("License: from file %s (%d bytes)", spec.LicensePath, len(license))
		} else {
			log.Warnf("Cannot read license_path %q: %v", spec.LicensePath, err)
		}
	}
	if license != "" {
		env["KONG_LICENSE_DATA"] = license
		env["KONG_TEST_LICENSE_DATA"] = license
	} else if spec.Edition == "enterprise" {
		log.Warnf("KONG_LICENSE_DATA is empty — EE features will not work")
		log.Warnf("Set via: env KONG_LICENSE_DATA, koda.yaml gateway.license_data, or gateway.license_path")
	}

	if tr.Run.Enabled {
		for k, v := range tr.Run.Env {
			env[k] = v
		}
		log.Debugf("Custom CA certificate configured at %s", tr.Run.MountPath)
	}

	result := make([]string, 0, len(env))
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	return result
}

func (e *Environment) buildKongEnv(sidecarEnv map[string]string) []string {
	return buildKongEnv(e.spec, e.kv, e.trust, sidecarEnv)
}

// checkDeprecatedEnv warns when spec uses deprecated KONG_* variable names.
// Package-level so OperationExecutor can call it without a full *Environment.
func checkDeprecatedEnv(spec RuntimeSpec, kv *versions.KongVersion) {
	for _, dep := range kv.Env.Deprecated {
		if _, set := spec.KongEnvOverrides[dep.Name]; set {
			log.Warnf("ENV %q deprecated since Kong %s: %s (use: %s)",
				dep.Name, dep.Since, dep.Message, dep.Replacement)
		}
	}
}


// checkEEPrereqs verifies that the required EE inputs are present.
// Package-level so it can be called from Up() or any executor.
func checkEEPrereqs(spec RuntimeSpec, kv *versions.KongVersion) error {
	var errs []string

	license := os.Getenv("KONG_LICENSE_DATA")
	if license == "" {
		license = spec.LicenseData
	}
	if license == "" && spec.LicensePath != "" {
		if data, err := os.ReadFile(spec.LicensePath); err == nil {
			license = strings.TrimSpace(string(data))
		}
	}
	if license == "" {
		errs = append(errs, "no license found — set one of:\n"+
			"    env KONG_LICENSE_DATA='...'\n"+
			"    koda.yaml: gateway.license_data: '...'\n"+
			"    koda.yaml: gateway.license_path: ./license.json")
	}

	if spec.BaseImage == "" {
		errs = append(errs, fmt.Sprintf("no EE image configured for Kong %s", kv.Version))
	}

	if len(errs) > 0 {
		msg := "Kong Enterprise pre-flight checks failed:\n"
		for _, e := range errs {
			msg += "  ✗ " + e + "\n"
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func (e *Environment) checkEEPrereqs() error { return checkEEPrereqs(e.spec, e.kv) }

