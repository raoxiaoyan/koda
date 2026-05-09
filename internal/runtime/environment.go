package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	dockernetwork "github.com/docker/docker/api/types/network"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	dockervolume "github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
	"github.com/moby/term"

	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/versions"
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

	testAssetsImageRef  string
	testImageRef        string
	developmentRevision string
}

const defaultKongPrefix = "/kong/servroot"

// NewEnvironment creates an Environment. Call Up() to start containers.
func NewEnvironment(
	cli *dockerclient.Client,
	ns Namespace,
	kv *versions.KongVersion,
	cfg *config.ProjectConfig,
	versionsDir string,
) (*Environment, error) {
	timeout, err := time.ParseDuration(cfg.Runtime.HealthTimeout)
	if err != nil {
		timeout = 120 * time.Second
	}
	return &Environment{
		cli:         cli,
		ns:          ns,
		kv:          kv,
		cfg:         cfg,
		uid:         ResolveUID(&cfg.Runtime),
		timeout:     timeout,
		versionsDir: versionsDir,
	}, nil
}

// ── Lifecycle ──────────────────────────────────────────────────────────────

// Up starts Postgres, ensures the test image exists, and runs migrations.
// Use 'koda build --force' before 'koda up' when you need a rebuild.
func (e *Environment) Up(ctx context.Context, projectPath string) error {
	log.Info("Starting environment", "kong", e.kv.Version, "edition", e.cfg.Gateway.Edition)
	log.Debugf("Namespace: %s", e.ns.Base)
	log.Debugf("Host UID:GID: %s", e.uid)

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

	testAssetsImg, testImg, err := e.ResolveTestImageRefs(ctx)
	if err != nil {
		return fmt.Errorf("resolving test image refs: %w", err)
	}
	if e.kv.IsDevelopmentAlias() && !builder.ImageExists(ctx, e.cli, testImg) && !builder.ImageExists(ctx, e.cli, testAssetsImg) {
		sourceRepo := e.kv.DevelopmentSourceRepo()
		sourceDir := builder.ResolveLocalRepoDir(sourceRepo, projectPath, e.versionsDir)
		if sourceDir != "" {
			log.Infof("Development assets source: local %s checkout at %s", sourceRepo, sourceDir)
		} else {
			log.Infof("Development assets source: GitHub archive for %s at commit %s", sourceRepo, e.DevelopmentRevision())
		}
		log.Step("Building development assets image %s", testAssetsImg)
		if err := builder.BuildDevelopmentAssetsImage(ctx, e.cli, baseImg, sourceRepo, e.DevelopmentRevision(), testAssetsImg, sourceDir, false); err != nil {
			return fmt.Errorf("building development assets image: %w", err)
		}
	}

	// Resolve or export the Dockerfile for the current version.
	// Priority: versions/{version}/Dockerfile.test > embedded Dockerfile.test
	dockerfilePath := e.ensureDockerfile(false)

	if err := builder.EnsureTestImage(ctx, e.cli, baseImg, testAssetsImg, testImg, dockerfilePath); err != nil {
		return fmt.Errorf("building test image: %w", err)
	}

	log.Step("Preparing Kong runtime volume %s", e.runtimeVolumeName())
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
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
			if err := builder.ExportDockerfile(versionDockerfile, e.baseImage(), e.exportTestAssetsImage(), templateDockerfile); err == nil {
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
		if err := builder.ExportDockerfile(versionDockerfile, e.baseImage(), e.exportTestAssetsImage(), templateDockerfile); err == nil {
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

// kongSpecDir returns the path to the Kong spec helpers directory for this version,
// if it exists under versions/<version>/spec/.
// Returns "" if not found — tests that don't use spec.helpers still work fine.
func (e *Environment) kongSpecDir() string {
	if e.versionsDir == "" {
		return ""
	}
	dir := filepath.Join(e.versionsDir, e.kv.AssetsRelease(), "spec")
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

// RunTests executes busted inside the Kong test container.
func (e *Environment) RunTests(ctx context.Context, projectPath string, bustedArgs []string) error {
	e.checkDeprecatedEnv()
	if err := e.clearRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("resetting Kong runtime volume: %w", err)
	}
	kongImage, err := e.kongImage(ctx)
	if err != nil {
		return fmt.Errorf("resolving Kong test image: %w", err)
	}

	specDir := e.cfg.Test.SpecDir
	if specDir == "" {
		specDir = "spec"
	}
	containerSpecDir := projectRelativePathToContainerPath(specDir)

	setupTestConf := strings.Join([]string{
		"tmp_conf=/tmp/koda_kong_tests.conf",
		"cp /kong/spec/kong_tests.conf $tmp_conf",
		"sed -i 's|^pg_host = .*|pg_host = postgres|' $tmp_conf",
		"sed -i 's|^pg_port = .*|pg_port = 5432|' $tmp_conf",
		"if grep -q '^pg_user = ' $tmp_conf; then sed -i 's|^pg_user = .*|pg_user = kong|' $tmp_conf; else echo 'pg_user = kong' >> $tmp_conf; fi",
		"sed -i 's|^pg_password = .*|pg_password = kong|' $tmp_conf",
		"sed -i 's|^pg_database = .*|pg_database = kong|' $tmp_conf",
		"export KONG_SPEC_TEST_CONF_PATH=$tmp_conf",
	}, " && ")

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
		Env:   e.buildKongEnv(nil),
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
// The test image (koda/kong:x.y.z-test) is preserved in Docker's image cache.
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
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}
	kongImage, err := e.kongImage(ctx)
	if err != nil {
		return fmt.Errorf("resolving Kong test image: %w", err)
	}

	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image:        kongImage,
		Cmd:          []string{"/bin/bash"},
		Env:          e.buildKongEnv(nil),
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
	kongImage, err := e.kongImage(ctx)
	if err != nil {
		return "", fmt.Errorf("resolving Kong test image: %w", err)
	}
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   []string{"bash", "-c", script, "koda-tail", filePath},
		Env:   e.buildKongEnv(nil),
	}, &container.HostConfig{
		Mounts:      e.kongMounts(projectPath, true),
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
	if len(e.cfg.Services.Custom) > 0 {
		log.Debugf("Custom services resolve relative bind mounts from plugin root %s", projectPath)
	}
	for _, service := range e.cfg.Services.Custom {
		log.Step("Starting custom service %s (%s)", service.Name, service.Image)
		if err := e.startCustomService(ctx, projectPath, service); err != nil {
			return fmt.Errorf("%s: %w", service.Name, err)
		}

		timeout := e.customServiceTimeout(service)
		log.Step("Waiting for custom service %s (timeout: %s)", service.Name, timeout)
		if err := e.waitForCustomService(ctx, service, timeout); err != nil {
			return fmt.Errorf("%s: %w", service.Name, err)
		}
		log.Success("Custom service is ready", "service", service.Name)
	}
	return nil
}

func (e *Environment) startCustomService(ctx context.Context, projectPath string, service config.CustomService) error {
	if service.Name == "" {
		return fmt.Errorf("custom service name is required")
	}
	if service.Image == "" {
		return fmt.Errorf("custom service image is required")
	}

	name := e.ns.ContainerName(service.Name)
	e.removeContainer(ctx, name) //nolint:errcheck

	if err := e.pullImage(ctx, service.Image); err != nil {
		return fmt.Errorf("pulling %s: %w", service.Image, err)
	}

	mounts, err := e.customServiceMounts(projectPath, service)
	if err != nil {
		return err
	}
	exposedPorts, portBindings, err := customServicePortBindings(service.Ports)
	if err != nil {
		return err
	}
	aliases := customServiceAliases(service)
	if len(aliases) > 0 {
		log.Debugf("Custom service %s network aliases: %s", service.Name, strings.Join(aliases, ", "))
	}
	if len(service.Ports) > 0 {
		log.Debugf("Custom service %s port specs: %s", service.Name, strings.Join(service.Ports, ", "))
	}

	resp, err := e.cli.ContainerCreate(ctx,
		&container.Config{
			Image:        service.Image,
			Cmd:          service.Command,
			Env:          flattenEnv(service.Env),
			ExposedPorts: exposedPorts,
		},
		&container.HostConfig{
			Mounts:       mounts,
			PortBindings: portBindings,
			NetworkMode:  container.NetworkMode(e.ns.NetworkName()),
		},
		&dockernetwork.NetworkingConfig{
			EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
				e.ns.NetworkName(): {Aliases: aliases},
			},
		},
		nil,
		name,
	)
	if err != nil {
		return fmt.Errorf("creating container: %w", err)
	}

	if err := e.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		e.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck
		return fmt.Errorf("starting container: %w", err)
	}

	return nil
}

func (e *Environment) waitForCustomService(ctx context.Context, service config.CustomService, timeout time.Duration) error {
	name := e.ns.ContainerName(service.Name)
	if service.Healthcheck == nil || service.Healthcheck.HTTP == nil {
		return WaitForContainer(ctx, e.cli, name, timeout)
	}

	hostPort, err := e.hostPortForContainerPort(ctx, name, service.Healthcheck.HTTP.Port)
	if err != nil {
		return err
	}

	path := service.Healthcheck.HTTP.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	client := &http.Client{Timeout: 2 * time.Second}
	url := "http://" + hostPort + path
	log.Debugf("Custom service %s HTTP healthcheck: %s", service.Name, url)
	return waitForHTTPService(ctx, client, url, timeout)
}

func (e *Environment) customServiceTimeout(service config.CustomService) time.Duration {
	if service.Healthcheck != nil && service.Healthcheck.Timeout != "" {
		if timeout, err := time.ParseDuration(service.Healthcheck.Timeout); err == nil {
			return timeout
		}
		log.Warnf("Invalid custom service health timeout %q for %s, using %s", service.Healthcheck.Timeout, service.Name, e.timeout)
	}
	return e.timeout
}

func (e *Environment) customServiceMounts(projectPath string, service config.CustomService) ([]mount.Mount, error) {
	mounts := make([]mount.Mount, 0, len(service.Mounts))
	for _, configured := range service.Mounts {
		if configured.Target == "" {
			return nil, fmt.Errorf("custom service %s mount target is required", service.Name)
		}

		mountType := mount.TypeBind
		if configured.Type != "" {
			switch configured.Type {
			case string(mount.TypeBind):
				mountType = mount.TypeBind
			case string(mount.TypeVolume):
				mountType = mount.TypeVolume
			default:
				return nil, fmt.Errorf("custom service %s mount type %q is not supported", service.Name, configured.Type)
			}
		}

		source := configured.Source
		if source == "" {
			return nil, fmt.Errorf("custom service %s mount source is required", service.Name)
		}
		if mountType == mount.TypeBind {
			resolvedSource := resolveCustomMountSource(projectPath, source)
			log.Debugf("Custom service %s bind mount: %s -> %s (plugin root %s)", service.Name, resolvedSource, configured.Target, projectPath)
			source = resolvedSource
		} else {
			log.Debugf("Custom service %s volume mount: %s -> %s", service.Name, source, configured.Target)
		}

		mounts = append(mounts, mount.Mount{
			Type:     mountType,
			Source:   source,
			Target:   configured.Target,
			ReadOnly: configured.ReadOnly,
		})
	}
	return mounts, nil
}

func resolveCustomMountSource(projectPath, source string) string {
	expanded := os.Expand(source, func(key string) string {
		if key == "PWD" {
			return projectPath
		}
		return os.Getenv(key)
	})
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded)
	}
	return filepath.Clean(filepath.Join(projectPath, expanded))
}

func flattenEnv(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	out := make([]string, 0, len(env))
	for key, value := range env {
		out = append(out, key+"="+value)
	}
	return out
}

func customServicePortBindings(specs []string) (nat.PortSet, nat.PortMap, error) {
	if len(specs) == 0 {
		return nil, nil, nil
	}

	exposedPorts, portBindings, err := nat.ParsePortSpecs(specs)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing custom service ports: %w", err)
	}
	return exposedPorts, portBindings, nil
}

func customServiceAliases(service config.CustomService) []string {
	aliases := []string{service.Name}
	if service.Alias != "" && service.Alias != service.Name {
		aliases = append(aliases, service.Alias)
	}
	return aliases
}

func (e *Environment) hostPortForContainerPort(ctx context.Context, containerName string, port int) (string, error) {
	info, err := e.cli.ContainerInspect(ctx, containerName)
	if err != nil {
		return "", fmt.Errorf("inspecting %s: %w", containerName, err)
	}
	if info.NetworkSettings == nil {
		return "", fmt.Errorf("container %s has no network settings", containerName)
	}

	binding := info.NetworkSettings.Ports[nat.Port(fmt.Sprintf("%d/tcp", port))]
	if len(binding) == 0 {
		return "", fmt.Errorf("custom service %s does not publish port %d/tcp required by the HTTP healthcheck", containerName, port)
	}

	hostIP := binding[0].HostIP
	if hostIP == "" || hostIP == "0.0.0.0" {
		hostIP = "127.0.0.1"
	}
	return hostIP + ":" + binding[0].HostPort, nil
}

func waitForHTTPService(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case tick := <-ticker.C:
			if tick.After(deadline) {
				return fmt.Errorf("timeout waiting for HTTP healthcheck %s after %s", rawURL, timeout)
			}

			request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
			if err != nil {
				return err
			}
			response, err := client.Do(request)
			if err != nil {
				continue
			}
			response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 400 {
				return nil
			}
		}
	}
}

func (e *Environment) runMigrations(ctx context.Context) error {
	cmd := e.kv.Migrations.BootstrapCmd
	if len(cmd) == 0 {
		cmd = []string{"kong", "migrations", "bootstrap"}
	}
	name := e.ns.ContainerName("migrations")
	kongImage, err := e.kongImage(ctx)
	if err != nil {
		return fmt.Errorf("resolving Kong test image: %w", err)
	}

	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		Cmd:   cmd,
		Env:   e.buildKongEnv(nil),
		// No User: run as kong to write Kong-owned dirs
	}, &container.HostConfig{
		NetworkMode: container.NetworkMode(e.ns.NetworkName()),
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
		`mkdir -p /kong/servroot/logs /kong/servroot/pids /kong/servroot/sockets && chown -R kong:kong /kong/servroot`,
	})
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

func (e *Environment) runRuntimeHelper(ctx context.Context, name string, cmd []string) error {
	containerName := e.ns.ContainerName(name)
	e.removeContainer(ctx, containerName) //nolint:errcheck
	kongImage, err := e.kongImage(ctx)
	if err != nil {
		return fmt.Errorf("resolving Kong test image: %w", err)
	}
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: kongImage,
		User:  "root",
		Cmd:   cmd,
	}, &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: e.runtimeVolumeName(),
			Target: defaultKongPrefix,
		}},
	}, nil, nil, containerName)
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

	if specHelpers := e.kongSpecDir(); specHelpers != "" {
		log.Debugf("Mounting Kong spec helpers from %s", specHelpers)
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   specHelpers,
			Target:   "/kong/spec",
			ReadOnly: true,
		})
	} else {
		assetsVersion := e.kv.AssetsRelease()
		log.Debugf("No Kong spec helpers found at versions/%s/spec/ — skipping mount", assetsVersion)
		if assetsVersion != e.kv.Version {
			log.Debugf("Kong alias %s reuses helper assets from versions/%s/spec/", e.kv.Version, assetsVersion)
		}
		log.Debugf("If your tests use 'require spec.helpers', add the files to versions/%s/spec/", assetsVersion)
	}

	return mounts
}

// buildKongEnv assembles all KONG_* env vars.
// Priority: version defaults < user config < required DB config < sidecarEnv
func (e *Environment) buildKongEnv(sidecarEnv map[string]string) []string {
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

// ResolveTestImageRefs returns the test-assets and test image tags for the current Kong selection.
// Development aliases resolve to commit-specific local tags derived from the base image revision label.
func (e *Environment) ResolveTestImageRefs(ctx context.Context) (string, string, error) {
	if e.testAssetsImageRef != "" && e.testImageRef != "" {
		return e.testAssetsImageRef, e.testImageRef, nil
	}

	testAssetsImg := builder.TestAssetsImageTag(e.kv.AssetsRelease())
	testImg := builder.TestImageTag(e.baseImage())
	e.developmentRevision = ""

	if e.kv.IsDevelopmentAlias() {
		revision, err := builder.ResolveImageRevision(ctx, e.cli, e.baseImage())
		if err != nil {
			return "", "", err
		}
		e.developmentRevision = revision
		testAssetsImg = builder.DevelopmentTestAssetsImageTag(e.kv.Version, revision)
		testImg = builder.TestImageTagWithVariant(e.baseImage(), revision)
	}

	e.testAssetsImageRef = testAssetsImg
	e.testImageRef = testImg
	return testAssetsImg, testImg, nil
}

func (e *Environment) exportTestAssetsImage() string {
	if e.testAssetsImageRef != "" {
		return e.testAssetsImageRef
	}
	return builder.TestAssetsImageTag(e.kv.AssetsRelease())
}

// DevelopmentRevision returns the resolved OCI revision for dev/dev-ee aliases.
func (e *Environment) DevelopmentRevision() string {
	return e.developmentRevision
}

// kongImage returns the image to use for all Kong containers (migrations, tests, shell).
// Always the test image so busted is available.
func (e *Environment) kongImage(ctx context.Context) (string, error) {
	_, testImg, err := e.ResolveTestImageRefs(ctx)
	if err != nil {
		return "", err
	}
	return testImg, nil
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
		name, ok := matchingNamespaceContainerName(ctr.Names, prefix)
		if !ok {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}

		if err := e.removeContainer(ctx, name); err != nil {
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
