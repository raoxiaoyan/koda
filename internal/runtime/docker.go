// Package runtime wraps the Docker SDK and provides Koda's container lifecycle management.
package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	dockerclient "github.com/docker/docker/client"
	"github.com/kong/koda/internal/log"
)

// NewDockerClient auto-detects the Docker socket and returns a connected client.
// Detection order:
//  1. DOCKER_HOST env var
//  2. /var/run/docker.sock   (Docker Desktop / Linux Engine)
//  3. ~/.colima/default/docker.sock (Colima default profile)
//  4. ~/.colima/<profile>/   (Colima named profiles)
//  5. ~/.rd/docker.sock      (Rancher Desktop)
//  6. ~/.orbstack/run/docker.sock (OrbStack)
func NewDockerClient() (*dockerclient.Client, error) {
	if os.Getenv("DOCKER_HOST") != "" {
		c, err := dockerclient.NewClientWithOpts(dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation())
		if err != nil {
			return nil, fmt.Errorf("connecting via DOCKER_HOST=%s: %w", os.Getenv("DOCKER_HOST"), err)
		}
		return c, nil
	}

	home, _ := os.UserHomeDir()
	candidates := []struct{ path, label string }{
		{"/var/run/docker.sock", "Docker Desktop / Engine"},
		{filepath.Join(home, ".colima", "default", "docker.sock"), "Colima (default)"},
		{filepath.Join(home, ".rd", "docker.sock"), "Rancher Desktop"},
		{filepath.Join(home, ".orbstack", "run", "docker.sock"), "OrbStack"},
	}

	// Scan for named Colima profiles
	colimaDir := filepath.Join(home, ".colima")
	if entries, err := os.ReadDir(colimaDir); err == nil {
		for _, e := range entries {
			if e.IsDir() && e.Name() != "default" {
				candidates = append(candidates, struct{ path, label string }{
					filepath.Join(colimaDir, e.Name(), "docker.sock"),
					"Colima (" + e.Name() + ")",
				})
			}
		}
	}

	var tried []string
	for _, c := range candidates {
		if _, err := os.Stat(c.path); err != nil {
			continue
		}
		host := "unix://" + c.path
		cli, err := dockerclient.NewClientWithOpts(
			dockerclient.WithHost(host),
			dockerclient.WithAPIVersionNegotiation(),
		)
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s (%s): %v", c.path, c.label, err))
			continue
		}
		if _, err := cli.Ping(context.Background()); err != nil {
			cli.Close()
			tried = append(tried, fmt.Sprintf("%s (%s): daemon not responding", c.path, c.label))
			continue
		}
		os.Setenv("DOCKER_HOST", host)
		log.Debugf("Docker socket: %s [%s]", c.path, c.label)
		return cli, nil
	}

	msg := "cannot connect to any Docker daemon.\n\nTried:\n"
	for _, t := range tried {
		msg += "  • " + t + "\n"
	}
	msg += "\nFixes:\n" +
		"  Colima:           colima start\n" +
		"  Docker Desktop:   open Docker Desktop\n" +
		"  Rancher Desktop:  open Rancher Desktop\n" +
		"  OrbStack:         open OrbStack\n" +
		"  Linux:            sudo systemctl start docker\n"
	return nil, fmt.Errorf("%s", msg)
}
