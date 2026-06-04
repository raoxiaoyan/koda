package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	dockernetwork "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
	dockerclient "github.com/docker/docker/client"
	"github.com/moby/term"

	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// OperationExecutor runs test, shell, and tail operations inside Kong containers.
type OperationExecutor struct {
	cli          *dockerclient.Client
	ns           Namespace
	kv           *versions.KongVersion
	spec         RuntimeSpec
	trust        trust.TrustResolution
	kongImageRef string
	vol          VolumeExecutor
}

// NewOperationExecutor creates an OperationExecutor for one environment.
func NewOperationExecutor(
	cli *dockerclient.Client,
	ns Namespace,
	kv *versions.KongVersion,
	spec RuntimeSpec,
	tr trust.TrustResolution,
	kongImageRef string,
	vol VolumeExecutor,
) OperationExecutor {
	return OperationExecutor{
		cli: cli, ns: ns, kv: kv, spec: spec, trust: tr,
		kongImageRef: kongImageRef, vol: vol,
	}
}

// RunTests executes busted inside the Kong test container.
// assetsDir is the pre-materialized host cache directory (empty string is allowed;
// the /kong mount is skipped when assets are not yet ready).
func (op *OperationExecutor) RunTests(ctx context.Context, projectPath, assetsDir string, bustedArgs []string) error {
	checkDeprecatedEnv(op.spec, op.kv)

	assetsVolName := op.ns.VolumeName("assets")
	volumeName := op.vol.VolumeName()

	specDir := op.spec.SpecDir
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
	log.Info("Running tests", "kong", op.kv.Version)
	log.Debugf("Command: %s", strings.Join(cmd, " "))

	mounts := kongMountsFrom(projectPath, true, assetsDir, assetsVolName, volumeName, op.trust)

	containerName := op.ns.ContainerName("test-run")
	removeContainer(ctx, op.cli, containerName) //nolint:errcheck
	resp, err := op.cli.ContainerCreate(ctx, &container.Config{
		Image: op.kongImageRef,
		Cmd:   cmd,
		Env:   buildKongEnv(op.spec, op.kv, op.trust, nil),
	}, &container.HostConfig{
		Mounts:      mounts,
		NetworkMode: container.NetworkMode(op.ns.NetworkName()),
	}, &dockernetwork.NetworkingConfig{
		EndpointsConfig: map[string]*dockernetwork.EndpointSettings{
			op.ns.NetworkName(): {},
		},
	}, nil, containerName)
	if err != nil {
		return fmt.Errorf("creating test container: %w", err)
	}
	defer op.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	out, err := op.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return fmt.Errorf("attaching: %w", err)
	}
	defer out.Close()

	if err := op.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting test container: %w", err)
	}

	if _, err := stdcopy.StdCopy(os.Stdout, os.Stderr, out.Reader); err != nil && !strings.Contains(err.Error(), "use of closed network connection") {
		return fmt.Errorf("streaming test output: %w", err)
	}

	statusCh, errCh := op.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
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

// Shell opens an interactive bash shell inside a Kong container.
// assetsDir is the pre-materialized host cache directory.
func (op *OperationExecutor) Shell(ctx context.Context, projectPath, assetsDir string) error {
	log.Infof("Opening shell in Kong %s (plugin mounted at /custom-plugin)", op.kv.Version)
	log.Infof("Type 'exit' to leave")

	assetsVolName := op.ns.VolumeName("assets")
	volumeName := op.vol.VolumeName()

	resp, err := op.cli.ContainerCreate(ctx, &container.Config{
		Image:        op.kongImageRef,
		Cmd:          []string{"/bin/bash"},
		Env:          buildKongEnv(op.spec, op.kv, op.trust, nil),
		WorkingDir:   "/custom-plugin",
		Tty:          true,
		OpenStdin:    true,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
	}, &container.HostConfig{
		Mounts:      kongMountsFrom(projectPath, false, assetsDir, assetsVolName, volumeName, op.trust),
		NetworkMode: container.NetworkMode(op.ns.NetworkName()),
	}, nil, nil, op.ns.ContainerName("shell"))
	if err != nil {
		return fmt.Errorf("creating shell container: %w", err)
	}
	defer op.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	// Attach BEFORE start — avoids losing early output
	hjResp, err := op.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdin: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return fmt.Errorf("attaching: %w", err)
	}
	defer hjResp.Close()

	inFd := os.Stdin.Fd()
	if term.IsTerminal(inFd) {
		oldState, err := term.SetRawTerminal(inFd)
		if err == nil {
			defer term.RestoreTerminal(inFd, oldState) //nolint:errcheck
		}
	}

	if err := op.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("starting shell: %w", err)
	}

	if ws, err := term.GetWinsize(inFd); err == nil {
		op.cli.ContainerResize(ctx, resp.ID, container.ResizeOptions{ //nolint:errcheck
			Width: uint(ws.Width), Height: uint(ws.Height),
		})
	}

	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(os.Stdout, hjResp.Reader)
		done <- err
	}()
	go func() {
		io.Copy(hjResp.Conn, os.Stdin)                                                   //nolint:errcheck
		op.cli.ContainerStop(context.Background(), resp.ID, container.StopOptions{}) //nolint:errcheck
	}()
	<-done
	return nil
}

// TailFile reads or follows a file through a short-lived Kong helper container.
// assetsDir is the pre-materialized host cache directory.
func (op *OperationExecutor) TailFile(ctx context.Context, projectPath, assetsDir, filePath string, tail int, follow bool) (string, error) {
	tailArg := fmt.Sprintf("%d", tail)
	if tail == 0 {
		tailArg = "+1"
	}

	script := fmt.Sprintf(`pattern="$1"; if [ -d "$pattern" ]; then pattern="${pattern%%/}/*"; fi; matches=(); while IFS= read -r match; do matches+=("$match"); done < <(compgen -G "$pattern"); if [ ${#matches[@]} -eq 0 ]; then echo "file not found: $1" >&2; exit 1; fi; exec tail -n %s -- "${matches[@]}"`, tailArg)
	if follow {
		script = fmt.Sprintf(`index=1; while [ $index -le 300 ]; do pattern="$1"; if [ -d "$pattern" ]; then pattern="${pattern%%/}/*"; fi; matches=(); while IFS= read -r match; do matches+=("$match"); done < <(compgen -G "$pattern"); if [ ${#matches[@]} -gt 0 ]; then exec tail -n %s -F -- "${matches[@]}"; fi; index=$((index + 1)); sleep 1; done; echo "tail file did not appear within 5 minutes: $1" >&2; exit 1`, tailArg)
	}

	assetsVolName := op.ns.VolumeName("assets")
	volumeName := op.vol.VolumeName()

	containerName := fmt.Sprintf("%s-tail", op.ns.Base)
	removeContainer(ctx, op.cli, containerName) //nolint:errcheck

	resp, err := op.cli.ContainerCreate(ctx, &container.Config{
		Image: op.kongImageRef,
		Cmd:   []string{"bash", "-c", script, "koda-tail", filePath},
		Env:   buildKongEnv(op.spec, op.kv, op.trust, nil),
	}, &container.HostConfig{
		Mounts:      kongMountsFrom(projectPath, true, assetsDir, assetsVolName, volumeName, op.trust),
		NetworkMode: container.NetworkMode(op.ns.NetworkName()),
	}, nil, nil, containerName)
	if err != nil {
		return "", fmt.Errorf("creating tail container: %w", err)
	}
	defer op.cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true}) //nolint:errcheck

	out, err := op.cli.ContainerAttach(ctx, resp.ID, container.AttachOptions{
		Stream: true, Stdout: true, Stderr: true,
	})
	if err != nil {
		return "", fmt.Errorf("attaching tail container: %w", err)
	}
	defer out.Close()

	if err := op.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("starting tail container: %w", err)
	}

	if follow {
		copyErrCh := make(chan error, 1)
		go func() {
			_, err := stdcopy.StdCopy(os.Stdout, os.Stderr, out.Reader)
			copyErrCh <- err
		}()

		statusCh, errCh := op.cli.ContainerWait(context.Background(), resp.ID, container.WaitConditionNotRunning)
		for {
			select {
			case <-ctx.Done():
				timeout := 1
				op.cli.ContainerStop(context.Background(), resp.ID, container.StopOptions{Timeout: &timeout}) //nolint:errcheck
				out.Close()                                                                                    //nolint:errcheck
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

	statusCh, errCh := op.cli.ContainerWait(ctx, resp.ID, container.WaitConditionNotRunning)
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
