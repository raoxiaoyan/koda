package runtime

// operations.go contains the user-facing Environment operations:
// RunTests, Shell, TailFile, FetchLogs, and their path-translation helpers.

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	dockernetwork "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/moby/term"

	"github.com/kong/koda/internal/log"
)

// ── Test execution ────────────────────────────────────────────────────────────

// RunTests executes busted inside the Kong test container.
func (x *OperationExecutor) RunTests(ctx context.Context, projectPath string, bustedArgs []string) error {
	e := x.env
	e.checkDeprecatedEnv()
	if err := e.validateCustomCACert(); err != nil {
		return err
	}
	if err := e.Volumes().ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.Volumes().clearRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("resetting Kong runtime volume: %w", err)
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

	runtimeSpec, err := e.ResolveRuntimeSpec(projectPath, true, nil)
	if err != nil {
		return err
	}

	containerName := e.ns.ContainerName("test-run")
	e.removeContainer(ctx, containerName) //nolint:errcheck
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: runtimeSpec.KongImage,
		Cmd:   cmd,
		Env:   runtimeSpec.KongEnv,
	}, &container.HostConfig{
		Mounts:      runtimeSpec.Mounts,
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

// ── Interactive shell ─────────────────────────────────────────────────────────

// Shell opens an interactive bash shell with TTY support.
// Correct order: Create → Attach → SetRawTerminal → Start → Resize → pipe I/O
func (x *OperationExecutor) Shell(ctx context.Context, projectPath string) error {
	e := x.env
	log.Infof("Opening shell in Kong %s (plugin mounted at /custom-plugin)", e.kv.Version)
	log.Infof("Type 'exit' to leave")
	if err := e.validateCustomCACert(); err != nil {
		return err
	}
	if err := e.Volumes().ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.Volumes().prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}
	runtimeSpec, err := e.ResolveRuntimeSpec(projectPath, false, nil)
	if err != nil {
		return err
	}

	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image:        runtimeSpec.KongImage,
		Cmd:          []string{"/bin/bash"},
		Env:          runtimeSpec.KongEnv,
		WorkingDir:   "/custom-plugin",
		Tty:          true,
		OpenStdin:    true,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
	}, &container.HostConfig{
		Mounts:      runtimeSpec.Mounts,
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

// ── Log/file access ───────────────────────────────────────────────────────────

// TailFile reads or follows a file through a short-lived Kong helper container
// so it can see the same runtime volume used by run/shell.
func (x *OperationExecutor) TailFile(ctx context.Context, projectPath, filePath string, tail int, follow bool) (string, error) {
	e := x.env
	if err := e.Volumes().prepareRuntimeVolume(ctx); err != nil {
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
	if err := e.Volumes().ensureAssetsVolume(ctx); err != nil {
		return "", err
	}
	runtimeSpec, err := e.ResolveRuntimeSpec(projectPath, true, nil)
	if err != nil {
		return "", err
	}
	resp, err := e.cli.ContainerCreate(ctx, &container.Config{
		Image: runtimeSpec.KongImage,
		Cmd:   []string{"bash", "-c", script, "koda-tail", filePath},
		Env:   runtimeSpec.KongEnv,
	}, &container.HostConfig{
		Mounts:      runtimeSpec.Mounts,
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
	}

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

// FetchLogs returns the last n lines of logs from a container.
func (x *OperationExecutor) FetchLogs(containerName string, tail int, follow bool) (string, error) {
	e := x.env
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

// ── Path translation helpers ──────────────────────────────────────────────────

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
