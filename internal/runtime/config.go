package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/trust"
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

// baseImage returns the official Kong image (no test tools).
func (e *Environment) baseImage() string {
	if e.cfg.Gateway.Image != "" {
		return e.cfg.Gateway.Image
	}
	return e.kv.ImageRef(e.cfg.Gateway.Edition)
}

// ResolveTestImage returns the local tag for the test image derived from the
// effective Kong base image. The test image is spec-agnostic — spec assets are
// bind-mounted at runtime, so a single tag covers every assets.use choice.
func (e *Environment) ResolveTestImage() string {
	if e.testImageRef == "" {
		e.testImageRef = builder.TestImageTag(e.cfg.Gateway.Edition, e.kv.Version)
	}
	return e.testImageRef
}

// kongImage returns the image to use for all Kong containers (migrations,
// tests, shell). Always the test image so busted is available.
func (e *Environment) kongImage() string {
	return e.ResolveTestImage()
}

func (x *ImageExecutor) pullImage(ctx context.Context, ref string) error {
	e := x.env
	_, _, err := e.cli.ImageInspectWithRaw(ctx, ref)
	if err == nil {
		log.Debugf("Image %s found in local cache", ref)
		return nil
	}

	reader, err := e.cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return err
	}
	defer reader.Close()
	return log.StreamPullOutput(reader, ref)
}

func (e *Environment) kongMounts(projectPath string, pluginReadOnly bool) []mount.Mount {
	trustResolution, err := e.resolveTrust()
	if err != nil {
		log.Warnf("Skipping custom CA certificate mount: %v", err)
		return e.kongMountsWithTrust(projectPath, pluginReadOnly, trust.RuntimeSpec{})
	}
	runtimeTrust := trust.RuntimeSpec{}
	if trustResolution != nil {
		runtimeTrust = trustResolution.Runtime
	}
	return e.kongMountsWithTrust(projectPath, pluginReadOnly, runtimeTrust)
}

func (e *Environment) kongMountsWithTrust(projectPath string, pluginReadOnly bool, runtimeTrust trust.RuntimeSpec) []mount.Mount {
	mounts := []mount.Mount{
		{
			Type:     mount.TypeBind,
			Source:   projectPath,
			Target:   "/custom-plugin",
			ReadOnly: pluginReadOnly,
		},
		{
			Type:   mount.TypeVolume,
			Source: e.Volumes().runtimeVolumeName(),
			Target: defaultKongPrefix,
		},
	}

	// Bind-mount the materialized assets tree at /kong so containers see
	// Makefile, bin/busted, spec/, and spec-ee/ regardless of how they were
	// fetched. The source cache stays on the host, but containers consume a
	// Docker-managed volume populated over the API so remote/VM daemons such as
	// Colima do not need direct access to the cache path.
	if e.assetsDir != "" {
		log.Debugf("Mounting test assets volume %s", e.Volumes().assetsVolumeName())
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeVolume,
			Source:   e.Volumes().assetsVolumeName(),
			Target:   "/kong",
			ReadOnly: true,
		})
	} else {
		log.Debugf("Skipping /kong mount: assets directory not materialized yet")
	}

	if runtimeTrust.Source != "" {
		log.Debugf("Mounting custom CA certificate %s", runtimeTrust.Source)
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   runtimeTrust.Source,
			Target:   runtimeTrust.Target,
			ReadOnly: true,
		})
	}

	return mounts
}

// buildKongEnv assembles all KONG_* env vars.
// Priority: version defaults < user config < required DB config < sidecarEnv
func (e *Environment) buildKongEnv(sidecarEnv map[string]string) []string {
	trustResolution, err := e.resolveTrust()
	if err != nil {
		log.Warnf("Skipping custom CA environment variables: %v", err)
		return e.buildKongEnvWithTrust(sidecarEnv, trust.RuntimeSpec{})
	}
	runtimeTrust := trust.RuntimeSpec{}
	if trustResolution != nil {
		runtimeTrust = trustResolution.Runtime
	}
	return e.buildKongEnvWithTrust(sidecarEnv, runtimeTrust)
}

func (e *Environment) buildKongEnvWithTrust(sidecarEnv map[string]string, runtimeTrust trust.RuntimeSpec) []string {
	env := map[string]string{}

	// Version-level defaults
	for k, v := range e.kv.Env.Defaults {
		env[k] = v
	}

	// User config
	for k, v := range e.cfg.KongConfig.Env {
		env[k] = v
	}

	// Sidecar env (Go/Python/JS plugin servers)
	for k, v := range sidecarEnv {
		env[k] = v
	}

	// Required DB config — fixed alias, never dynamic hostname
	env["KONG_DATABASE"] = "postgres"
	env["KONG_PG_HOST"] = "postgres"
	env["KONG_PG_PORT"] = "5432"
	env["KONG_PG_USER"] = "kong"
	env["KONG_PG_PASSWORD"] = "kong"
	env["KONG_PG_DATABASE"] = "kong"
	env["KONG_PREFIX"] = defaultKongPrefix
	env["KONG_TEST_PREFIX"] = defaultKongPrefix

	// Kong test helpers prefer KONG_TEST_* in some flows.
	// Keep them aligned with runtime DB settings to avoid fallback to localhost.
	env["KONG_TEST_PG_HOST"] = env["KONG_PG_HOST"]
	env["KONG_TEST_PG_PORT"] = env["KONG_PG_PORT"]
	env["KONG_TEST_PG_USER"] = env["KONG_PG_USER"]
	env["KONG_TEST_PG_PASSWORD"] = env["KONG_PG_PASSWORD"]
	env["KONG_TEST_PG_DATABASE"] = env["KONG_PG_DATABASE"]

	// Plugin path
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

	// Auto-set KONG_PLUGINS from declared plugins
	if len(e.cfg.Plugins) > 0 {
		env["KONG_PLUGINS"] = e.cfg.AllPluginNames()
	}

	// Enterprise license priority: environment variable > koda.yaml license_data > license_path file.
	license := os.Getenv("KONG_LICENSE_DATA")
	if license != "" {
		log.Debugf("License: from env KONG_LICENSE_DATA (%d bytes)", len(license))
	}
	if license == "" && e.cfg.Gateway.LicenseData != "" {
		license = e.cfg.Gateway.LicenseData
		log.Debugf("License: from koda.yaml gateway.license_data (%d bytes)", len(license))
	}
	if license == "" && e.cfg.Gateway.LicensePath != "" {
		if data, err := os.ReadFile(e.cfg.Gateway.LicensePath); err == nil {
			license = strings.TrimSpace(string(data))
			log.Debugf("License: from file %s (%d bytes)", e.cfg.Gateway.LicensePath, len(license))
		} else {
			log.Warnf("Cannot read license_path %q: %v", e.cfg.Gateway.LicensePath, err)
		}
	}
	if license != "" {
		env["KONG_LICENSE_DATA"] = license
		env["KONG_TEST_LICENSE_DATA"] = license
	} else if e.cfg.Gateway.Edition == "enterprise" {
		log.Warnf("KONG_LICENSE_DATA is empty — EE features will not work")
		log.Warnf("Set via: env KONG_LICENSE_DATA, koda.yaml gateway.license_data, or gateway.license_path")
	}

	if runtimeTrust.Target != "" {
		for k, v := range runtimeTrust.Env {
			env[k] = v
		}
		log.Debugf("Custom CA certificate configured at %s", runtimeTrust.Target)
	}

	result := make([]string, 0, len(env))
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	return result
}

func (e *Environment) validateCustomCACert() error {
	if _, err := e.resolveTrust(); err != nil {
		return err
	}
	return nil
}

func (e *Environment) resolveTrust() (*trust.Resolution, error) {
	if e.cfg == nil {
		e.trust = nil
		return &trust.Resolution{}, nil
	}
	path := strings.TrimSpace(e.cfg.Runtime.CustomCACert)
	if path == "" {
		e.trust = nil
		return &trust.Resolution{}, nil
	}
	if e.trust != nil && e.trust.ResolvedPath == path {
		return e.trust, nil
	}

	resolved, err := trust.ResolveOptional(path)
	if err != nil {
		return nil, err
	}
	e.trust = resolved
	return resolved, nil
}

func (e *Environment) TrustResolution() (*trust.Resolution, error) {
	return e.resolveTrust()
}

func (e *Environment) checkDeprecatedEnv() {
	for _, dep := range e.kv.Env.Deprecated {
		if _, set := e.cfg.KongConfig.Env[dep.Name]; set {
			log.Warnf("ENV %q deprecated since Kong %s: %s (use: %s)",
				dep.Name, dep.Since, dep.Message, dep.Replacement)
		}
	}
}

func (e *Environment) checkEEPrereqs() error {
	var errs []string

	// Check the license across the three supported sources in priority order.
	license := os.Getenv("KONG_LICENSE_DATA")
	if license == "" {
		license = e.cfg.Gateway.LicenseData
	}
	if license == "" && e.cfg.Gateway.LicensePath != "" {
		if data, err := os.ReadFile(e.cfg.Gateway.LicensePath); err == nil {
			license = strings.TrimSpace(string(data))
		}
	}
	if license == "" {
		errs = append(errs, "no license found — set one of:\n"+
			"    env KONG_LICENSE_DATA='...'\n"+
			"    koda.yaml: gateway.license_data: '...'\n"+
			"    koda.yaml: gateway.license_path: ./license.json")
	}

	if e.cfg.Gateway.Image == "" && e.kv.ImageRef("enterprise") == ":" {
		errs = append(errs, fmt.Sprintf("no EE image configured for Kong %s", e.kv.Version))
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
