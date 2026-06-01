package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	dockernetwork "github.com/docker/docker/api/types/network"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/moby/term"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/pluginserver"
	"github.com/kong/koda/internal/versions"
	"gopkg.in/yaml.v3"
)

// Environment manages the lifecycle of one Koda test environment.
type Environment struct {
	cli         *dockerclient.Client
	ns          Namespace
	kv          *versions.KongVersion
	cfg         *config.ProjectConfig
	uid         ResolvedUID
	timeout     time.Duration
	versionsDir string // path to koda's versions/ directory
	// project is the absolute plugin project root. Kept on the struct so
	// helpers that decide configuration based on neighbouring directories
	// (e.g. auto-detecting a sibling kong/kong-ee checkout) do not need it
	// threaded through every call.
	project string

	testImageRef string
	assetsDir    string // host directory materialized by internal/assets, mounted at /kong
	customCACert *cacert.Resolved

	// revisionLabelFn reads org.opencontainers.image.revision from an image.
	// Defaults to imageRevisionLabel; overridable in tests to avoid Docker calls.
	revisionLabelFn func(ctx context.Context, cli *dockerclient.Client, ref string) (string, error)

	pluginRegistryOnce sync.Once
	pluginRegistry     pluginserver.Registry
}

const defaultKongPrefix = "/kong/servroot"
const defaultErrorLogPath = defaultKongPrefix + "/logs/error.log"

// NewEnvironment creates an Environment. Call Up() to start containers.
// projectPath is the absolute plugin project root; pass "" if unknown.
func NewEnvironment(
	cli *dockerclient.Client,
	ns Namespace,
	kv *versions.KongVersion,
	cfg *config.ProjectConfig,
	versionsDir string,
	projectPath string,
) (*Environment, error) {
	timeout, err := time.ParseDuration(cfg.Runtime.HealthTimeout)
	if err != nil {
		timeout = 120 * time.Second
	}
	return &Environment{
		cli:             cli,
		ns:              ns,
		kv:              kv,
		cfg:             cfg,
		uid:             ResolveUID(&cfg.Runtime),
		timeout:         timeout,
		versionsDir:     versionsDir,
		project:         projectPath,
		revisionLabelFn: imageRevisionLabel,
	}, nil
}

// ── Lifecycle ──────────────────────────────────────────────────────────────

// Up starts Postgres, ensures the test image exists, and runs migrations.
// Use 'koda build --force' before 'koda up' when you need a rebuild.
func (e *Environment) Up(ctx context.Context, projectPath string) error {
	log.Info("Starting environment", "kong", e.kv.Version, "edition", e.cfg.Gateway.Edition)
	log.Debugf("Namespace: %s", e.ns.Base)
	log.Debugf("Host UID:GID: %s", e.uid)
	if err := e.validateCustomCACert(); err != nil {
		return err
	}

	// EE pre-flight
	if e.cfg.Gateway.Edition == "enterprise" {
		if err := e.checkEEPrereqs(); err != nil {
			return err
		}
	}

	// Network
	log.Step("Creating isolated network %s", e.ns.NetworkName())
	if _, err := EnsureNetwork(ctx, e.cli, e.ns); err != nil {
		return err
	}

	// PostgreSQL
	if e.cfg.Services.Postgres {
		log.Step("Starting PostgreSQL (%s)", e.kv.PostgresImage())
		if err := e.startPostgres(ctx); err != nil {
			return fmt.Errorf("postgres: %w", err)
		}
		log.Step("Waiting for PostgreSQL (timeout: %s)", e.timeout)
		if err := WaitForContainer(ctx, e.cli, e.ns.ContainerName("postgres"), e.timeout); err != nil {
			return fmt.Errorf("postgres health: %w", err)
		}
		log.Success("PostgreSQL is ready")
	}

	if err := e.startCustomServices(ctx, projectPath); err != nil {
		return fmt.Errorf("custom services: %w", err)
	}

	// Test image build.
	baseImg := e.baseImage()
	if e.cfg.Gateway.Image == "" && !e.kv.HasImageForEdition(e.cfg.Gateway.Edition) {
		return fmt.Errorf("no %s image configured for Kong %s", e.cfg.Gateway.Edition, e.kv.Version)
	}
	log.Step("Pulling base Kong image %s", baseImg)
	if err := e.pullImage(ctx, baseImg); err != nil {
		return fmt.Errorf("pulling %s: %w", baseImg, err)
	}

	testImg := e.ResolveTestImage()

	// Materialize spec assets to a host cache directory; bind-mounted later.
	if err := e.ensureAssets(ctx); err != nil {
		return fmt.Errorf("preparing test assets: %w", err)
	}

	// Resolve or export the Dockerfile for the current version.
	// Priority: versions/{version}/Dockerfile.test > embedded Dockerfile.test
	dockerfilePath := e.ensureDockerfile(false)

	if err := builder.EnsureTestImage(ctx, e.cli, baseImg, testImg, dockerfilePath, e.cfg.Runtime.CustomCACert); err != nil {
		return fmt.Errorf("building test image: %w", err)
	}

	log.Step("Preparing Kong runtime volume %s", e.runtimeVolumeName())
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}

	// Build external (Go) plugin servers into a volume Kong mounts read-only.
	if err := e.ensurePluginServers(ctx); err != nil {
		return fmt.Errorf("plugin servers: %w", err)
	}

	// Migrations
	if e.cfg.Services.Postgres && e.kv.Migrations.BootstrapRequired {
		log.Step("Running Kong migrations bootstrap")
		if err := e.runMigrations(ctx); err != nil {
			return fmt.Errorf("migrations: %w", err)
		}
		log.Success("Migrations complete")
	}

	log.Success("Environment ready", "kong", e.kv.Version)
	return nil
}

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

// RunTests executes busted inside the Kong test container.
func (e *Environment) RunTests(ctx context.Context, projectPath string, bustedArgs []string) error {
	e.checkDeprecatedEnv()
	if err := e.validateCustomCACert(); err != nil {
		return err
	}
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.ensurePluginServers(ctx); err != nil {
		return fmt.Errorf("plugin servers: %w", err)
	}
	if err := e.clearRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("resetting Kong runtime volume: %w", err)
	}
	kongImage := e.kongImage()

	specDir := e.cfg.Test.SpecDir
	if specDir == "" {
		specDir = "spec"
	}
	containerSpecDir := projectRelativePathToContainerPath(specDir)

	setupTestConfParts := []string{
		"tmp_conf=/tmp/koda_kong_tests.conf",
		"cp /kong/spec/kong_tests.conf $tmp_conf",
		"sed -i 's|^pg_host = .*|pg_host = postgres|' $tmp_conf",
		"sed -i 's|^pg_port = .*|pg_port = 5432|' $tmp_conf",
		"if grep -q '^pg_user = ' $tmp_conf; then sed -i 's|^pg_user = .*|pg_user = kong|' $tmp_conf; else echo 'pg_user = kong' >> $tmp_conf; fi",
		"sed -i 's|^pg_password = .*|pg_password = kong|' $tmp_conf",
		"sed -i 's|^pg_database = .*|pg_database = kong|' $tmp_conf",
	}
	if commands := kongConfOverrideCommands("$tmp_conf", pluginserver.ConfigFromSpecs(e.pluginServerSpecs())); len(commands) > 0 {
		setupTestConfParts = append(setupTestConfParts, strings.Join(commands, " && "))
	}
	setupTestConfParts = append(setupTestConfParts, "export KONG_SPEC_TEST_CONF_PATH=$tmp_conf")
	setupTestConf := strings.Join(setupTestConfParts, " && ")

	testArgs := []string{"--output=gtest", containerSpecDir}

	helperPath := filepath.Join(projectPath, filepath.FromSlash(specDir), "helpers.lua")
	if _, err := os.Stat(helperPath); err == nil {
		testArgs = append([]string{"--helper=" + projectRelativePathToContainerPath(filepath.ToSlash(filepath.Join(specDir, "helpers.lua")))}, testArgs...)
	}

	if len(bustedArgs) > 0 {
		testArgs = normalizeBustedArgs(projectPath, bustedArgs)
	}

	cmd := []string{"bash", "-c", setupTestConf + " && cd /kong && bin/busted " + shellJoinArgs(testArgs)}

	log.Info("Running tests", "kong", e.kv.Version)
	log.Debugf("Command: %s", strings.Join(cmd, " "))

	mounts := e.kongMounts(projectPath, true)

	containerName := e.ns.ContainerName("test-run")
	e.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   cmd,
		Env:   e.buildKongEnv(),
	}, &container.HostConfig{
		Mounts:      mounts,
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
	}, &dockernetwork.NetworkingConfig{
		EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
			e.ns.NetworkName(): {},
		},
	}, nil, containerName)
	if err != nil {
		return fmt.Errorf("creating test container: %w", err)
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	out, err := e.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return fmt.Errorf("attaching: %w", err)
	}
	defer out.Close()

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting test container: %w", err)
	}

	if _, err := stdcopy.StdCopy(os.Stdout, os.Stderr, out.Reader); err != nil && !strings.Contains(err.Error(), "use of closed network connection") {
		return fmt.Errorf("streaming test output: %w", err)
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("waiting: %w", err)
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			return fmt.Errorf("tests exited with code %d\n  Tip: run 'koda tail' to inspect Kong error.log, or use 'koda tail -f' while tests are running",
				status.StatusCode)
		}
	}
	return nil
}

func kongConfOverrideCommands(confPath string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return nil
	}
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	commands := make([]string, 0, len(keys))
	for _, key := range keys {
		commands = append(commands, fmt.Sprintf(
			"tmp_next=$(mktemp) && grep -v '^%s = ' %s > \"$tmp_next\" || true && printf '%%s = %%s\\n' %s %s >> \"$tmp_next\" && mv \"$tmp_next\" %s",
			key,
			confPath,
			shellQuoteArg(key),
			shellQuoteArg(overrides[key]),
			confPath,
		))
	}
	return commands
}

func normalizeBustedArgs(projectPath string, args []string) []string {
	normalized := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]

		switch {
		case arg == "--helper" && i+1 < len(args):
			normalized = append(normalized, arg)
			i++
			helperArg := args[i]
			if mapped, ok := projectArgToContainerPath(projectPath, helperArg); ok {
				helperArg = mapped
			}
			normalized = append(normalized, helperArg)
			continue
		case strings.HasPrefix(arg, "--helper="):
			helperArg := strings.TrimPrefix(arg, "--helper=")
			if mapped, ok := projectArgToContainerPath(projectPath, helperArg); ok {
				arg = "--helper=" + mapped
			}
		default:
			if mapped, ok := projectArgToContainerPath(projectPath, arg); ok {
				arg = mapped
			}
		}

		normalized = append(normalized, arg)
	}
	return normalized
}

func projectArgToContainerPath(projectPath, arg string) (string, bool) {
	if arg == "" || strings.HasPrefix(arg, "-") {
		return "", false
	}

	if arg == "/custom-plugin" || strings.HasPrefix(arg, "/custom-plugin/") {
		return arg, true
	}

	if filepath.IsAbs(arg) {
		return hostPathToContainerPath(projectPath, arg)
	}

	cleaned := filepath.Clean(arg)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", false
	}

	if strings.ContainsAny(arg, "*?[") {
		return projectRelativePathToContainerPath(arg), true
	}

	if cleaned == "." || strings.Contains(filepath.ToSlash(cleaned), "/") {
		return projectRelativePathToContainerPath(cleaned), true
	}

	candidate := filepath.Join(projectPath, cleaned)
	if _, err := os.Stat(candidate); err == nil {
		return projectRelativePathToContainerPath(cleaned), true
	}

	return "", false
}

func hostPathToContainerPath(projectPath, hostPath string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(projectPath), filepath.Clean(hostPath))
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return projectRelativePathToContainerPath(rel), true
}

func projectRelativePathToContainerPath(rel string) string {
	cleaned := filepath.Clean(rel)
	if cleaned == "." {
		return "/custom-plugin"
	}
	return "/custom-plugin/" + filepath.ToSlash(cleaned)
}

func shellJoinArgs(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, shellQuoteArg(arg))
	}
	return strings.Join(quoted, " ")
}

func shellQuoteArg(arg string) string {
	if arg == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}

// Down removes all containers and the network. No files left on host.
// The test image (koda-<spec>-<edition>:<kong-version>) is preserved in Docker's image cache.
func (e *Environment) Down(ctx context.Context) error {
	log.Info("Tearing down", "ns", e.ns.Base)
	removed, err := e.removeNamespaceContainers(ctx)
	if err != nil {
		log.Warnf("Could not fully remove namespace containers: %v", err)
	}
	for _, name := range removed {
		log.Step("Removed %s", name)
	}
	if err := RemoveNetwork(ctx, e.cli, e.ns); err != nil {
		log.Warnf("Could not remove network: %v", err)
	} else {
		log.Step("Removed network %s", e.ns.NetworkName())
	}
	removedVolumes, err := e.removeNamespaceVolumes(ctx)
	if err != nil {
		log.Warnf("Could not fully remove namespace volumes: %v", err)
	}
	for _, name := range removedVolumes {
		log.Step("Removed volume %s", name)
	}
	log.Success("Environment cleaned up")
	return nil
}

// Shell opens an interactive bash shell with TTY support.
// Correct order: Create → Attach → SetRawTerminal → Start → Resize → pipe I/O
func (e *Environment) Shell(ctx context.Context, projectPath string) error {
	log.Infof("Opening shell in Kong %s (plugin mounted at /custom-plugin)", e.kv.Version)
	log.Infof("Type 'exit' to leave")
	if err := e.validateCustomCACert(); err != nil {
		return err
	}
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.ensurePluginServers(ctx); err != nil {
		return fmt.Errorf("plugin servers: %w", err)
	}
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}
	kongImage := e.kongImage()

	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image:        kongImage,
		Cmd:          []string{"/bin/bash"},
		Env:          e.buildKongEnv(),
		WorkingDir:   "/custom-plugin",
		Tty:          true,
		OpenStdin:    true,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
	}, &container.HostConfig{
		Mounts:      e.kongMounts(projectPath, false),
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
	}, nil, nil, e.ns.ContainerName("shell"))
	if err != nil {
		return fmt.Errorf("creating shell container: %w", err)
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	// Attach BEFORE start — avoids losing early output
	hjResp, err := e.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdin: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return fmt.Errorf("attaching: %w", err)
	}
	defer hjResp.Close()

	// Switch local terminal to raw mode — moby/term API (not golang.org/x/term)
	inFd := os.Stdin.Fd() // uintptr
	if term.IsTerminal(inFd) {
		oldState, err := term.SetRawTerminal(inFd)
		if err == nil {
			defer term.RestoreTerminal(inFd, oldState) //nolint:errcheck
		}
	}

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting shell: %w", err)
	}

	// Sync TTY size
	if ws, err := term.GetWinsize(inFd); err == nil {
		e.cli.ContainerResize(ctx, resp.ID, container.ResizeOptions{ //nolint:errcheck
			Width: uint(ws.Width), Height: uint(ws.Height),
		})
	}

	// Bidirectional pipe
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(os.Stdout, hjResp.Reader)
		done <- err
	}()
	go func() {
		io.Copy(hjResp.Conn, os.Stdin)                                              //nolint:errcheck
		e.cli.ContainerStop(context.Background(), resp.ID, container.StopOptions{}) //nolint:errcheck
	}()
	<-done
	return nil
}

// TailFile reads or follows a file through a short-lived Kong helper container
// so it can see the same runtime volume used by run/shell.
func (e *Environment) TailFile(ctx context.Context, projectPath, filePath string, tail int, follow bool) (string, error) {
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return "", fmt.Errorf("runtime volume: %w", err)
	}

	tailArg := fmt.Sprintf("%d", tail)
	if tail == 0 {
		tailArg = "+1"
	}

	script := fmt.Sprintf(`pattern="$1"; if [ -d "$pattern" ]; then pattern="${pattern%%/}/*"; fi; matches=(); while IFS= read -r match; do matches+=("$match"); done < <(compgen -G "$pattern"); if [ ${#matches[@]} -eq 0 ]; then echo "file not found: $1" >&2; exit 1; fi; exec tail -n %s -- "${matches[@]}"`, tailArg)
	if follow {
		script = fmt.Sprintf(`index=1; while [ $index -le 300 ]; do pattern="$1"; if [ -d "$pattern" ]; then pattern="${pattern%%/}/*"; fi; matches=(); while IFS= read -r match; do matches+=("$match"); done < <(compgen -G "$pattern"); if [ ${#matches[@]} -gt 0 ]; then exec tail -n %s -F -- "${matches[@]}"; fi; index=$((index + 1)); sleep 1; done; echo "tail file did not appear within 5 minutes: $1" >&2; exit 1`, tailArg)
	}

	containerName := fmt.Sprintf("%s-tail", e.ns.Base)
	e.removeContainer(ctx, containerName) //nolint:errcheck
	kongImage := e.kongImage()
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   []string{"bash", "-c", script, "koda-tail", filePath},
		Env:   e.buildKongEnv(),
	}, &container.HostConfig{
		Mounts:      e.tailMounts(),
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
	}, nil, nil, containerName)
	if err != nil {
		return "", fmt.Errorf("creating tail container: %w", err)
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	out, err := e.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return "", fmt.Errorf("attaching tail container: %w", err)
	}
	defer out.Close()

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("starting tail container: %w", err)
	}

	if follow {
		copyErrCh := make(chan error, 1)
		go func() {
			_, err := stdcopy.StdCopy(os.Stdout, os.Stderr, out.Reader)
			copyErrCh <- err
		}()

		statusCh, errCh := e.cli.ContainerWait(context.Background(), resp.ID, container.WaitConditionNotRunning)
		for {
			select {
			case <-ctx.Done():
				timeout := 1
				e.cli.ContainerStop(context.Background(), resp.ID, container.StopOptions{Timeout: &timeout}) //nolint:errcheck
				out.Close()                                                                                  //nolint:errcheck
				return "", nil
			case err := <-copyErrCh:
				if ctx.Err() != nil {
					return "", nil
				}
				if err != nil {
					return "", fmt.Errorf("streaming tail output: %w", err)
				}
			case err := <-errCh:
				if ctx.Err() != nil {
					return "", nil
				}
				if err != nil {
					return "", fmt.Errorf("waiting for tail container: %w", err)
				}
			case status := <-statusCh:
				if ctx.Err() != nil {
					return "", nil
				}
				if status.StatusCode != 0 {
					return "", fmt.Errorf("tail exited with code %d", status.StatusCode)
				}
				return "", nil
			}
		}
	} else {
		var stdoutBuf strings.Builder
		var stderrBuf strings.Builder
		if _, err := stdcopy.StdCopy(&stdoutBuf, &stderrBuf, out.Reader); err != nil {
			return "", err
		}

		statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
		select {
		case err := <-errCh:
			if err != nil {
				return "", fmt.Errorf("waiting for tail container: %w", err)
			}
		case status := <-statusCh:
			if status.StatusCode != 0 {
				msg := strings.TrimSpace(stderrBuf.String())
				if msg == "" {
					msg = fmt.Sprintf("tail exited with code %d", status.StatusCode)
				}
				return stdoutBuf.String(), fmt.Errorf("%s", msg)
			}
		}
		return stdoutBuf.String(), nil
	}
}

func (e *Environment) tailMounts() []mount.Mount {
	mounts := []mount.Mount{{
		Type:   mount.TypeVolume,
		Source: e.runtimeVolumeName(),
		Target: defaultKongPrefix,
	}}
	mounts = append(mounts, e.pluginTailMounts()...)
	return mounts
}

// FetchLogs returns the last n lines of logs from a container.
func (e *Environment) FetchLogs(containerName string, tail int, follow bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tailStr := fmt.Sprintf("%d", tail)
	if tail == 0 {
		tailStr = "all"
	}

	reader, err := e.cli.ContainerLogs(ctx, containerName, container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     follow,
		Tail:       tailStr,
		Timestamps: true,
	})
	if err != nil {
		return "", err
	}
	defer reader.Close()

	if follow {
		stdcopy.StdCopy(os.Stdout, os.Stderr, reader) //nolint:errcheck
		return "", nil
	}
	var buf strings.Builder
	stdcopy.StdCopy(&buf, &buf, reader) //nolint:errcheck
	return strings.TrimSpace(buf.String()), nil
}

// ── Internal helpers ───────────────────────────────────────────────────────

func (e *Environment) startPostgres(ctx context.Context) error {
	pgImage := e.kv.PostgresImage()
	name := e.ns.ContainerName("postgres")
	e.removeContainer(ctx, name) //nolint:errcheck

	if err := e.pullImage(ctx, pgImage); err != nil {
		return fmt.Errorf("pulling %s: %w", pgImage, err)
	}

	_, err := e.cli.ContainerCreate(ctx,
		&container.Config{
			Image: pgImage,
			Env:   []string{"POSTGRES_USER=kong", "POSTGRES_PASSWORD=kong", "POSTGRES_DB=kong"},
			Healthcheck: &container.HealthConfig{
				Test:     []string{"CMD-SHELL", "pg_isready -U kong -d kong"},
				Interval: 2 * time.Second,
				Timeout:  5 * time.Second,
				Retries:  15,
			},
		},
		&container.HostConfig{NetworkMode: container.NetworkMode(e.ns.NetworkName())},
		// Fixed alias — fixes Issue #259: no dynamic hostname dependency
		&dockernetwork.NetworkingConfig{
			EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
				e.ns.NetworkName(): {Aliases: []string{"postgres"}},
			},
		},
		nil, name,
	)
	if err != nil {
		return err
	}
	return e.cli.ContainerStart(ctx, name, container.StartOptions{})
}

func (e *Environment) startCustomServices(ctx context.Context, projectPath string) error {
	if len(e.cfg.Services.CustomCompose) == 0 {
		return nil
	}

	log.Step("Starting compose custom services (%d)", len(e.cfg.Services.CustomCompose))
	if err := e.startComposeCustomServices(ctx, projectPath); err != nil {
		return err
	}
	return nil
}

func (e *Environment) startComposeCustomServices(ctx context.Context, projectPath string) error {
	composeFile, err := e.writeCustomComposeFile(projectPath)
	if err != nil {
		return err
	}
	defer os.Remove(composeFile)

	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", composeFile, "--project-name", e.composeProjectName(), "up", "-d", "--wait")
	cmd.Env = append(os.Environ(),
		"KODA_PROJECT="+projectPath,
		"NETWORK_NAME="+e.ns.NetworkName(),
	)
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(output))
	if trimmed != "" {
		log.Debugf("docker compose output:\n%s", trimmed)
	}
	if err != nil {
		if trimmed == "" {
			return fmt.Errorf("docker compose up: %w", err)
		}
		return fmt.Errorf("docker compose up: %w\n%s", err, trimmed)
	}
	return nil
}

func (e *Environment) composeProjectName() string {
	replacer := strings.NewReplacer(".", "-", "/", "-", " ", "-")
	return replacer.Replace(strings.ToLower(e.ns.Base))
}

func (e *Environment) writeCustomComposeFile(projectPath string) (string, error) {
	spec, err := e.customComposeSpec(projectPath)
	if err != nil {
		return "", err
	}

	contents, err := yaml.Marshal(spec)
	if err != nil {
		return "", fmt.Errorf("encoding custom compose file: %w", err)
	}

	file, err := os.CreateTemp("", "koda-custom-compose-*.yaml")
	if err != nil {
		return "", fmt.Errorf("creating custom compose file: %w", err)
	}
	defer file.Close()

	if _, err := file.Write(contents); err != nil {
		return "", fmt.Errorf("writing custom compose file: %w", err)
	}
	return file.Name(), nil
}

func (e *Environment) customComposeSpec(projectPath string) (map[string]any, error) {
	services := map[string]any{}
	networks := map[string]any{}
	serviceNames := make([]string, 0, len(e.cfg.Services.CustomCompose))
	for name := range e.cfg.Services.CustomCompose {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	for _, serviceName := range serviceNames {
		rawService, ok := e.cfg.Services.CustomCompose[serviceName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("services.custom.%s must be a mapping", serviceName)
		}
		service := cloneComposeValue(rawService).(map[string]any)
		normalizedNetworks, err := e.normalizeComposeServiceNetworks(projectPath, service)
		if err != nil {
			return nil, fmt.Errorf("services.custom.%s.networks: %w", serviceName, err)
		}
		service["networks"] = normalizedNetworks
		registerComposeNetworks(networks, normalizedNetworks)
		services[serviceName] = service
	}

	spec := map[string]any{"services": services}
	if len(networks) > 0 {
		spec["networks"] = networks
	}
	return spec, nil
}

func (e *Environment) normalizeComposeServiceNetworks(projectPath string, service map[string]any) (any, error) {
	vars := map[string]string{"NETWORK_NAME": e.ns.NetworkName()}
	raw, ok := service["networks"]
	if !ok || raw == nil {
		return []any{e.ns.NetworkName()}, nil
	}

	switch typed := raw.(type) {
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			name, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("network entries must be strings")
			}
			out = append(out, expandCustomServiceValue(projectPath, vars, name))
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[expandCustomServiceValue(projectPath, vars, key)] = value
		}
		return out, nil
	default:
		return nil, fmt.Errorf("must be a list or mapping")
	}
}

func registerComposeNetworks(networks map[string]any, normalized any) {
	add := func(name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if _, exists := networks[name]; exists {
			return
		}
		networks[name] = map[string]any{
			"external": true,
			"name":     name,
		}
	}

	switch typed := normalized.(type) {
	case []any:
		for _, item := range typed {
			if name, ok := item.(string); ok {
				add(name)
			}
		}
	case map[string]any:
		for key := range typed {
			add(key)
		}
	}
}

func cloneComposeValue(raw any) any {
	switch typed := raw.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[key] = cloneComposeValue(value)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, value := range typed {
			out[i] = cloneComposeValue(value)
		}
		return out
	default:
		return raw
	}
}

func expandCustomServiceValue(projectPath string, vars map[string]string, value string) string {
	return os.Expand(value, func(key string) string {
		switch key {
		case "PWD", "KODA_PROJECT":
			return projectPath
		}
		if vars != nil {
			if resolved, ok := vars[key]; ok {
				return resolved
			}
		}
		return os.Getenv(key)
	})
}

func (e *Environment) runMigrations(ctx context.Context) error {
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return fmt.Errorf("preparing test assets for migrations: %w", err)
	}

	cmd := e.kv.Migrations.BootstrapCmd
	if len(cmd) == 0 {
		cmd = []string{"kong", "migrations", "bootstrap"}
	}
	name := e.ns.ContainerName("migrations")
	kongImage := e.kongImage()

	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   cmd,
		Env:   e.buildKongEnv(),
		// No User: run as kong to write Kong-owned dirs
	}, &container.HostConfig{
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
		// Mount the runtime prefix plus the /kong assets tree. Some Kong
		// versions read fixtures from /kong/spec during bootstrap (for example
		// enterprise 3.9.1.2 expects kong_spec.crt there).
		Mounts: e.migrationMounts(),
	}, nil, nil, name)
	if err != nil {
		return err
	}

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return err
	case status := <-statusCh:
		if status.StatusCode != 0 {
			logs := e.fetchContainerLogs(resp.ID)
			e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
			return fmt.Errorf("migrations exited with code %d\n\n── migration output ──\n%s\n── end ──",
				status.StatusCode, logs)
		}
	}
	e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
	return nil
}

func (e *Environment) migrationMounts() []mount.Mount {
	mounts := []mount.Mount{{
		Type:   mount.TypeVolume,
		Source: e.runtimeVolumeName(),
		Target: defaultKongPrefix,
	}}

	if e.assetsDir != "" {
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeVolume,
			Source:   e.assetsVolumeName(),
			Target:   "/kong",
			ReadOnly: true,
		})
	}

	mounts = append(mounts, e.pluginRuntimeMounts()...)

	resolvedCACert, err := e.resolveCustomCACert()
	if err != nil {
		log.Warnf("Skipping custom CA certificate mount for migrations: %v", err)
	} else if resolvedCACert != nil {
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   resolvedCACert.HostPath,
			Target:   cacert.RuntimeMountPath,
			ReadOnly: true,
		})
	}

	return mounts
}

func (e *Environment) runtimeVolumeName() string {
	return e.ns.VolumeName("servroot")
}

func (e *Environment) ensureRuntimeVolume(ctx context.Context) error {
	_, err := e.cli.VolumeCreate(ctx, dockervolume.CreateOptions{
		Name: e.runtimeVolumeName(),
		Labels: map[string]string{
			"koda": "true",
			"ns":   e.ns.Base,
		},
	})
	return err
}

func (e *Environment) prepareRuntimeVolume(ctx context.Context) error {
	if err := e.ensureRuntimeVolume(ctx); err != nil {
		return err
	}
	return e.runRuntimeHelper(ctx, "runtime-init", []string{
		"bash",
		"-c",
		runtimeInitScript(),
	})
}

func runtimeInitScript() string {
	return `mkdir -p /kong/servroot/logs /kong/servroot/pids /kong/servroot/sockets && touch ` + defaultErrorLogPath + ` && chown -R kong:kong /kong/servroot`
}

func (e *Environment) removeRuntimeVolume(ctx context.Context) error {
	err := e.cli.VolumeRemove(ctx, e.runtimeVolumeName(), true)
	if dockerclient.IsErrNotFound(err) {
		return nil
	}
	return err
}

func (e *Environment) clearRuntimeVolume(ctx context.Context) error {
	if err := e.removeRuntimeVolume(ctx); err == nil {
		return e.prepareRuntimeVolume(ctx)
	} else {
		log.Debugf("Could not remove runtime volume %s, clearing contents instead: %v", e.runtimeVolumeName(), err)
	}

	if err := e.ensureRuntimeVolume(ctx); err != nil {
		return err
	}
	if err := e.runRuntimeHelper(ctx, "runtime-cleanup", []string{
		"bash",
		"-c",
		`find /kong/servroot -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null || true`,
	}); err != nil {
		return err
	}
	return e.prepareRuntimeVolume(ctx)
}

func (e *Environment) validateCustomCACert() error {
	if _, err := e.resolveCustomCACert(); err != nil {
		return fmt.Errorf("custom CA certificate: %w", err)
	}
	return nil
}

func (e *Environment) resolveCustomCACert() (*cacert.Resolved, error) {
	if e.cfg == nil {
		e.customCACert = nil
		return nil, nil
	}
	if strings.TrimSpace(e.cfg.Runtime.CustomCACert) == "" {
		e.customCACert = nil
		return nil, nil
	}
	if e.customCACert != nil && e.customCACert.HostPath == e.cfg.Runtime.CustomCACert {
		return e.customCACert, nil
	}

	resolved, err := cacert.ResolveOptional(e.cfg.Runtime.CustomCACert)
	if err != nil {
		return nil, err
	}
	e.customCACert = resolved
	if resolved != nil {
		e.cfg.Runtime.CustomCACert = resolved.HostPath
	}
	return resolved, nil
}

func (e *Environment) runRuntimeHelper(ctx context.Context, name string, cmd []string) error {
	containerName := e.ns.ContainerName(name)
	kongImage := e.kongImage()
	config := &container.Config{
		Image: kongImage,
		User:  "root",
		Cmd:   cmd,
	}
	hostConfig := &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		}},
	}
	resp, err := e.createRuntimeContainer(ctx, containerName, config, hostConfig)
	if err != nil {
		return err
	}
	defer e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return err
	}

	statusCh, errCh := e.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
	case status := <-statusCh:
		if status.StatusCode != 0 {
			return fmt.Errorf("%s exited with code %d", name, status.StatusCode)
		}
	}
	return nil
}

// createRuntimeContainer removes any container occupying name and creates a
// fresh one. Docker frees a removed container's name asynchronously, so a
// create issued right after a force-remove (e.g. a previous helper's deferred
// cleanup) can still fail with a name conflict; retry until the name is free
// or the context is done.
func (e *Environment) createRuntimeContainer(ctx context.Context, name string, config *container.Config, hostConfig *container.HostConfig) (container.CreateResponse, error) {
	const maxAttempts = 25
	var lastErr error
	for range maxAttempts {
		e.removeContainer(ctx, name) //nolint:errcheck
		resp, err := e.cli.ContainerCreate(ctx, config, hostConfig, nil, nil, name)
		if err == nil {
			return resp, nil
		}
		if !isContainerNameConflict(err) {
			return container.CreateResponse{}, err
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return container.CreateResponse{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return container.CreateResponse{}, lastErr
}

// isContainerNameConflict reports whether err is Docker's "name already in use"
// conflict, raised when a container name has not yet been released.
func isContainerNameConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "is already in use")
}

func (e *Environment) kongMounts(projectPath string, pluginReadOnly bool) []mount.Mount {
	mounts := []mount.Mount{
		{
			Type:     mount.TypeBind,
			Source:   projectPath,
			Target:   "/custom-plugin",
			ReadOnly: pluginReadOnly,
		},
		{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		},
	}

	// Bind-mount the materialized assets tree at /kong so containers see
	// Makefile, bin/busted, spec/, and spec-ee/ regardless of how they were
	// fetched. The source cache stays on the host, but containers consume a
	// Docker-managed volume populated over the API so remote/VM daemons such as
	// Colima do not need direct access to the cache path.
	if e.assetsDir != "" {
		log.Debugf("Mounting test assets volume %s", e.assetsVolumeName())
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeVolume,
			Source:   e.assetsVolumeName(),
			Target:   "/kong",
			ReadOnly: true,
		})
	} else {
		log.Debugf("Skipping /kong mount: assets directory not materialized yet")
	}

	// Mount prepared plugin-server runtime artifacts and persistent logs.
	mounts = append(mounts, e.pluginRuntimeMounts()...)

	// Mount custom CA certificate if provided.
	resolvedCACert, err := e.resolveCustomCACert()
	if err != nil {
		log.Warnf("Skipping custom CA certificate mount: %v", err)
	} else if resolvedCACert != nil {
		log.Debugf("Mounting custom CA certificate %s", resolvedCACert.HostPath)
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   resolvedCACert.HostPath,
			Target:   cacert.RuntimeMountPath,
			ReadOnly: true,
		})
	}

	return mounts
}

// buildKongEnv assembles all KONG_* env vars.
// Priority: version defaults < user config < plugin-server env < required DB config
func (e *Environment) buildKongEnv() []string {
	env := map[string]string{}

	// Version-level defaults
	for k, v := range e.kv.Env.Defaults {
		env[k] = v
	}

	// User config
	for k, v := range e.cfg.KongConfig.Env {
		env[k] = v
	}

	// Plugin-server env: point Kong at the prepared plugin server runtimes so it
	// launches them as embedded plugin servers.
	for k, v := range pluginserver.EnvFromSpecs(e.pluginServerSpecs()) {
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

	// Custom CA certificate: set environment variables to point to mounted certificate
	if e.cfg.Runtime.CustomCACert != "" {
		cacert.ApplyRuntimeEnv(env)
		log.Debugf("Custom CA certificate configured at %s", cacert.RuntimeMountPath)
	}

	result := make([]string, 0, len(env))
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	return result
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

func (e *Environment) pullImage(ctx context.Context, ref string) error {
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

func (e *Environment) removeContainer(ctx context.Context, name string) error {
	timeout := 5
	e.cli.ContainerStop(ctx, name, container.StopOptions{Timeout: &timeout}) //nolint:errcheck
	return e.cli.ContainerRemove(ctx, name, container.RemoveOptions{Force: true})
}

func (e *Environment) removeNamespaceContainers(ctx context.Context) ([]string, error) {
	containers, err := e.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}

	prefix := e.ns.Base + "-"
	var removed []string
	var removeErrs []string
	seen := make(map[string]struct{})

	for _, ctr := range containers {
		name, target, ok := composeManagedContainer(ctr, prefix, e.composeProjectName())
		if !ok {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}

		if err := e.removeContainer(ctx, target); err != nil {
			if !dockerclient.IsErrNotFound(err) {
				removeErrs = append(removeErrs, fmt.Sprintf("%s: %v", name, err))
			}
			continue
		}
		removed = append(removed, name)
	}

	if len(removeErrs) > 0 {
		return removed, fmt.Errorf(strings.Join(removeErrs, "; "))
	}
	return removed, nil
}

func composeManagedContainer(ctr dockertypes.Container, prefix, composeProject string) (displayName, target string, ok bool) {
	if name, matched := matchingNamespaceContainerName(ctr.Names, prefix); matched {
		return name, name, true
	}
	if ctr.Labels["com.docker.compose.project"] != composeProject {
		return "", "", false
	}
	if len(ctr.Names) > 0 {
		name := strings.TrimPrefix(ctr.Names[0], "/")
		if name != "" {
			return name, ctr.ID, true
		}
	}
	if ctr.ID == "" {
		return "", "", false
	}
	shortID := ctr.ID
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}
	return shortID, ctr.ID, true
}

func (e *Environment) removeNamespaceVolumes(ctx context.Context) ([]string, error) {
	volumes, err := e.cli.VolumeList(ctx, dockervolume.ListOptions{})
	if err != nil {
		return nil, err
	}

	prefix := e.ns.Base + "-"
	var removed []string
	var removeErrs []string
	seen := make(map[string]struct{})

	for _, vol := range volumes.Volumes {
		if vol == nil || !strings.HasPrefix(vol.Name, prefix) {
			continue
		}
		if _, exists := seen[vol.Name]; exists {
			continue
		}
		seen[vol.Name] = struct{}{}

		if err := e.cli.VolumeRemove(ctx, vol.Name, true); err != nil {
			if !dockerclient.IsErrNotFound(err) {
				removeErrs = append(removeErrs, fmt.Sprintf("%s: %v", vol.Name, err))
			}
			continue
		}
		removed = append(removed, vol.Name)
	}

	if len(removeErrs) > 0 {
		return removed, fmt.Errorf(strings.Join(removeErrs, "; "))
	}
	return removed, nil
}

func matchingNamespaceContainerName(names []string, prefix string) (string, bool) {
	for _, name := range names {
		trimmed := strings.TrimPrefix(name, "/")
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed, true
		}
	}
	return "", false
}

func (e *Environment) fetchContainerLogs(containerID string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reader, err := e.cli.ContainerLogs(ctx, containerID, container.LogsOptions{
		ShowStdout: true, ShowStderr: true, Tail: "100",
	})
	if err != nil {
		return fmt.Sprintf("(could not fetch logs: %v)", err)
	}
	defer reader.Close()
	var buf strings.Builder
	stdcopy.StdCopy(&buf, &buf, reader) //nolint:errcheck
	out := strings.TrimSpace(buf.String())
	if out == "" {
		return "(container produced no output)"
	}
	return out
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

// ListRunningEnvironments lists all koda-managed containers.
func ListRunningEnvironments(ctx context.Context, cli *dockerclient.Client) ([]string, error) {
	ctrs, err := cli.ContainerList(ctx, container.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", "koda=true")),
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ctrs))
	for _, c := range ctrs {
		if len(c.Names) > 0 {
			names = append(names, strings.TrimPrefix(c.Names[0], "/"))
		}
	}
	return names, nil
}

// LegacyOrphan describes a docker resource left behind by an older koda
// release (pre BuildSpec naming). It is reported by FindLegacyOrphans so
// `koda cache orphans` can offer to clean them up.
type LegacyOrphan struct {
	Kind string // "image" | "container" | "volume" | "network"
	Name string
	ID   string
}

// FindLegacyOrphans enumerates docker resources whose names match the
// pre-BuildSpec koda naming scheme but no longer follow the current one. It
// is intentionally conservative: only resources clearly named `koda-...` and
// not matching the current `koda-<buildSpec>-` prefix are reported. Resources
// belonging to the current BuildSpec are never returned even if cold.
func FindLegacyOrphans(ctx context.Context, cli *dockerclient.Client) ([]LegacyOrphan, error) {
	current := NamespacePrefix()
	legacy := LegacyNamespacePrefix()
	var out []LegacyOrphan

	images, err := cli.ImageList(ctx, image.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing images: %w", err)
	}
	for _, img := range images {
		for _, tag := range img.RepoTags {
			if isLegacyKodaImageTag(tag, current) {
				out = append(out, LegacyOrphan{Kind: "image", Name: tag, ID: img.ID})
			}
		}
	}

	ctrs, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	for _, ctr := range ctrs {
		for _, n := range ctr.Names {
			name := strings.TrimPrefix(n, "/")
			if strings.HasPrefix(name, legacy) && !strings.HasPrefix(name, current) {
				out = append(out, LegacyOrphan{Kind: "container", Name: name, ID: ctr.ID})
				break
			}
		}
	}

	vols, err := cli.VolumeList(ctx, dockervolume.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing volumes: %w", err)
	}
	for _, v := range vols.Volumes {
		if v == nil {
			continue
		}
		if strings.HasPrefix(v.Name, legacy) && !strings.HasPrefix(v.Name, current) {
			out = append(out, LegacyOrphan{Kind: "volume", Name: v.Name})
		}
	}

	nets, err := cli.NetworkList(ctx, dockertypes.NetworkListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing networks: %w", err)
	}
	for _, nw := range nets {
		if strings.HasPrefix(nw.Name, legacy) && !strings.HasPrefix(nw.Name, current) {
			out = append(out, LegacyOrphan{Kind: "network", Name: nw.Name, ID: nw.ID})
		}
	}

	return out, nil
}

// PruneLegacyOrphans removes every orphan returned by FindLegacyOrphans.
// Errors are logged at warn level and the function continues so a single
// missing resource does not block the rest of the cleanup. Returns the slice
// of orphans that were successfully removed.
func PruneLegacyOrphans(ctx context.Context, cli *dockerclient.Client, orphans []LegacyOrphan) []LegacyOrphan {
	var removed []LegacyOrphan
	for _, o := range orphans {
		var err error
		switch o.Kind {
		case "container":
			err = cli.ContainerRemove(ctx, o.ID, container.RemoveOptions{Force: true})
		case "image":
			_, err = cli.ImageRemove(ctx, o.ID, image.RemoveOptions{Force: true, PruneChildren: true})
		case "volume":
			err = cli.VolumeRemove(ctx, o.Name, true)
		case "network":
			err = cli.NetworkRemove(ctx, o.Name)
		}
		if err != nil {
			if dockerclient.IsErrNotFound(err) {
				continue
			}
			log.Warnf("Could not remove legacy %s %q: %v", o.Kind, o.Name, err)
			continue
		}
		removed = append(removed, o)
	}
	return removed
}

// isLegacyKodaImageTag returns true for image tags produced by older koda
// releases (pre BuildSpec naming): `koda/kong*` or `koda/<repo>:<tag>-test`.
// Tags belonging to the current BuildSpec (`koda-<spec>-...`) are excluded.
func isLegacyKodaImageTag(tag, currentPrefix string) bool {
	if strings.HasPrefix(tag, currentPrefix) {
		return false
	}
	if strings.HasPrefix(tag, "koda/") && strings.HasSuffix(tag, "-test") {
		return true
	}
	if strings.HasPrefix(tag, "koda-") && !strings.HasPrefix(tag, currentPrefix) {
		return true
	}
	return false
}
