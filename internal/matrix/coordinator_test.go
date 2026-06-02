package matrix

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

type fakeRegistry struct {
	resolved map[string]*versions.KongVersion
	inRange  []*versions.KongVersion
	all      []*versions.KongVersion
}

func (f fakeRegistry) Resolve(spec string) (*versions.KongVersion, error) {
	if kv, ok := f.resolved[spec]; ok {
		return kv, nil
	}
	return nil, errors.New("missing version")
}

func (f fakeRegistry) InRange(_, _ string) []*versions.KongVersion { return f.inRange }
func (f fakeRegistry) All() []*versions.KongVersion                { return f.all }

type fakeRunner struct{}

func (fakeRunner) RunVersion(_ context.Context, version *versions.KongVersion) Result {
	return Result{Version: version.Version, DB: "postgres", Passed: 1, Elapsed: 10 * time.Millisecond}
}

func TestResolveVersionsPrefersExplicitMatrixVersions(t *testing.T) {
	registry := fakeRegistry{resolved: map[string]*versions.KongVersion{
		"3.9.0":  {Version: "3.9.0"},
		"3.10.0": {Version: "3.10.0"},
	}}

	resolved, err := ResolveVersions(&config.ProjectConfig{Matrix: config.MatrixConfig{GatewayVersions: []string{"3.9.0", "3.10.0"}}}, registry)
	if err != nil {
		t.Fatalf("ResolveVersions: %v", err)
	}
	if len(resolved) != 2 || resolved[0].Version != "3.9.0" || resolved[1].Version != "3.10.0" {
		t.Fatalf("unexpected versions: %#v", resolved)
	}
}

func TestResolveVersionsFallsBackToAllWhenRangeEmpty(t *testing.T) {
	registry := fakeRegistry{all: []*versions.KongVersion{{Version: "3.9.0"}, {Version: "3.10.0"}}}
	resolved, err := ResolveVersions(&config.ProjectConfig{}, registry)
	if err != nil {
		t.Fatalf("ResolveVersions: %v", err)
	}
	if len(resolved) != 2 {
		t.Fatalf("len(resolved) = %d, want 2", len(resolved))
	}
}

func TestCoordinatorRunPreservesOrder(t *testing.T) {
	results := Coordinator{Concurrency: 2, Runner: fakeRunner{}}.Run(context.Background(), []*versions.KongVersion{{Version: "3.9.0"}, {Version: "3.10.0"}})
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}
	if results[0].Version != "3.9.0" || results[1].Version != "3.10.0" {
		t.Fatalf("unexpected results order: %#v", results)
	}
	if HasFailures(results) {
		t.Fatal("expected successful results")
	}
}
