package runtime

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
)


// Shell opens an interactive bash shell with TTY support.
func (e *Environment) Shell(ctx context.Context, projectPath string) error {
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return err
	}
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}
	return e.op.Shell(ctx, projectPath, e.assetsDir)
}

// TailFile reads or follows a file through a short-lived Kong helper container.
func (e *Environment) TailFile(ctx context.Context, projectPath, filePath string, tail int, follow bool) (string, error) {
	if err := e.prepareRuntimeVolume(ctx); err != nil {
		return "", fmt.Errorf("runtime volume: %w", err)
	}
	if err := e.ensureAssetsVolume(ctx); err != nil {
		return "", err
	}
	return e.op.TailFile(ctx, projectPath, e.assetsDir, filePath, tail, follow)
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
