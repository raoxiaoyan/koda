package runtime

import (
	"context"
	"fmt"
	"time"

	"github.com/docker/docker/client"
)

// WaitForContainer polls until the container is healthy or the timeout expires.
func WaitForContainer(ctx context.Context, cli *client.Client, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case t := <-ticker.C:
			if t.After(deadline) {
				return fmt.Errorf("timeout waiting for %q after %s", name, timeout)
			}
			state, err := containerHealthState(ctx, cli, name)
			if err != nil {
				continue
			}
			switch state {
			case "healthy":
				return nil
			case "unhealthy":
				return fmt.Errorf("container %q is unhealthy", name)
			case "none", "":
				running, err := isRunning(ctx, cli, name)
				if err == nil && running {
					return nil
				}
			}
		}
	}
}

func (x *NetworkExecutor) WaitForContainer(ctx context.Context, name string, timeout time.Duration) error {
	e := x.env
	return WaitForContainer(ctx, e.cli, name, timeout)
}

func containerHealthState(ctx context.Context, cli *client.Client, name string) (string, error) {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return "", err
	}
	if info.State == nil {
		return "", fmt.Errorf("no state")
	}
	if info.State.Health == nil {
		return "none", nil
	}
	return info.State.Health.Status, nil
}

func isRunning(ctx context.Context, cli *client.Client, name string) (bool, error) {
	info, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		return false, err
	}
	return info.State != nil && info.State.Running, nil
}
