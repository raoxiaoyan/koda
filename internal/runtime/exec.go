package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/docker/docker/pkg/stdcopy"
	"github.com/moby/term"

	"github.com/kong/koda/internal/log"
)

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
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}
	kongImage := e.kongImage()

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
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return "", err
	}
	kongImage := e.kongImage()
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
