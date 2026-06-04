package app

import (
	"testing"

	"github.com/kong/koda/internal/versions"
)

func TestMatrixExecutionPlanZeroValue(t *testing.T) {
	var p MatrixExecutionPlan
	if p.Config.ProjectRoot != "" {
		t.Error("zero-value MatrixExecutionPlan should have empty ProjectRoot")
	}
	if len(p.Versions) != 0 {
		t.Error("zero-value MatrixExecutionPlan should have nil Versions")
	}
}

func TestMatrixExecutionPlanCarriesVersions(t *testing.T) {
	p := MatrixExecutionPlan{
		Config: ResolvedConfig{ProjectRoot: "/workspace"},
		Versions: []*versions.KongVersion{
			{Version: "3.7.0"},
			{Version: "3.8.0"},
		},
	}
	if len(p.Versions) != 2 {
		t.Errorf("Versions len = %d, want 2", len(p.Versions))
	}
	if p.Versions[0].Version != "3.7.0" {
		t.Errorf("Versions[0].Version = %q, want 3.7.0", p.Versions[0].Version)
	}
	if p.Config.ProjectRoot != "/workspace" {
		t.Errorf("Config.ProjectRoot = %q, want /workspace", p.Config.ProjectRoot)
	}
}
