// Package runtime wraps the Docker SDK and provides Koda's container lifecycle management.
package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"

	dockerclient "github.com/docker/docker/client"
	"github.com/kong/koda/internal/log"
)

type dockerHostCandidate struct {
	host     string
	path     string
	label    string
	skipStat bool
}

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
	candidates := dockerHostCandidates(goruntime.GOOS, home)

	var tried []string
	for _, c := range candidates {
		if !c.skipStat {
			if _, err := os.Stat(c.path); err != nil {
				continue
			}
		}
		cli, err := dockerclient.NewClientWithOpts(
			dockerclient.WithHost(c.host),
			dockerclient.WithAPIVersionNegotiation(),
		)
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s (%s): %v", c.host, c.label, err))
			continue
		}
		if _, err := cli.Ping(context.Background()); err != nil {
			cli.Close()
			tried = append(tried, fmt.Sprintf("%s (%s): daemon not responding", c.host, c.label))
			continue
		}
		os.Setenv("DOCKER_HOST", c.host)
		log.Debugf("Docker host: %s [%s]", c.host, c.label)
		return cli, nil
	}

	msg := "cannot connect to any Docker daemon.\n\nTried:\n"
	for _, t := range tried {
		msg += "  • " + t + "\n"
	}
	msg += "\nFixes:\n" +
		"  Windows:          open Docker Desktop and ensure the default engine is running\n" +
		"  Colima:           colima start\n" +
		"  Docker Desktop:   open Docker Desktop\n" +
		"  Rancher Desktop:  open Rancher Desktop\n" +
		"  OrbStack:         open OrbStack\n" +
		"  Linux:            sudo systemctl start docker\n"
	return nil, fmt.Errorf("%s", msg)
}

func dockerHostCandidates(goos, home string) []dockerHostCandidate {
	candidates := make([]dockerHostCandidate, 0, 8)

	if goos == "windows" {
		candidates = append(candidates, dockerHostCandidate{
			host:     "npipe:////./pipe/docker_engine",
			path:     `//./pipe/docker_engine`,
			label:    "Docker Desktop",
			skipStat: true,
		})
	}

	candidates = append(candidates,
		dockerHostCandidate{host: "unix:///var/run/docker.sock", path: "/var/run/docker.sock", label: "Docker Desktop / Engine"},
		dockerHostCandidate{host: "unix://" + filepath.Join(home, ".colima", "default", "docker.sock"), path: filepath.Join(home, ".colima", "default", "docker.sock"), label: "Colima (default)"},
		dockerHostCandidate{host: "unix://" + filepath.Join(home, ".rd", "docker.sock"), path: filepath.Join(home, ".rd", "docker.sock"), label: "Rancher Desktop"},
		dockerHostCandidate{host: "unix://" + filepath.Join(home, ".orbstack", "run", "docker.sock"), path: filepath.Join(home, ".orbstack", "run", "docker.sock"), label: "OrbStack"},
	)

	colimaDir := filepath.Join(home, ".colima")
	if entries, err := os.ReadDir(colimaDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name() == "default" {
				continue
			}
			path := filepath.Join(colimaDir, entry.Name(), "docker.sock")
			candidates = append(candidates, dockerHostCandidate{
				host:  "unix://" + path,
				path:  path,
				label: "Colima (" + entry.Name() + ")",
			})
		}
	}

	return candidates
}
