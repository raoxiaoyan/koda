package runtime

import (
	"path/filepath"
	"testing"
)

func TestDockerHostCandidatesIncludesWindowsDockerDesktopPipe(t *testing.T) {
	candidates := dockerHostCandidates("windows", `C:\Users\tester`)
	if len(candidates) == 0 {
		t.Fatal("expected at least one candidate")
	}

	first := candidates[0]
	if first.host != "npipe:////./pipe/docker_engine" {
		t.Fatalf("expected Windows Docker Desktop named pipe host, got %q", first.host)
	}
	if first.label != "Docker Desktop" {
		t.Fatalf("expected Docker Desktop label, got %q", first.label)
	}
	if !first.skipStat {
		t.Fatal("expected Windows named pipe candidate to skip os.Stat probing")
	}
}

func TestDockerHostCandidatesIncludesUnixSocketCandidates(t *testing.T) {
	home := "/tmp/home"
	candidates := dockerHostCandidates("linux", home)
	if len(candidates) < 4 {
		t.Fatalf("expected unix socket candidates, got %d", len(candidates))
	}

	want := []dockerHostCandidate{
		{host: "unix:///var/run/docker.sock", path: "/var/run/docker.sock", label: "Docker Desktop / Engine"},
		{host: "unix:///tmp/home/.colima/default/docker.sock", path: filepath.Join(home, ".colima", "default", "docker.sock"), label: "Colima (default)"},
		{host: "unix:///tmp/home/.rd/docker.sock", path: filepath.Join(home, ".rd", "docker.sock"), label: "Rancher Desktop"},
		{host: "unix:///tmp/home/.orbstack/run/docker.sock", path: filepath.Join(home, ".orbstack", "run", "docker.sock"), label: "OrbStack"},
	}

	for index, candidate := range want {
		if candidates[index].host != candidate.host {
			t.Fatalf("candidate %d host: expected %q, got %q", index, candidate.host, candidates[index].host)
		}
		if candidates[index].path != candidate.path {
			t.Fatalf("candidate %d path: expected %q, got %q", index, candidate.path, candidates[index].path)
		}
		if candidates[index].label != candidate.label {
			t.Fatalf("candidate %d label: expected %q, got %q", index, candidate.label, candidates[index].label)
		}
		if candidates[index].skipStat {
			t.Fatalf("candidate %d should not skip os.Stat probing", index)
		}
	}
}
