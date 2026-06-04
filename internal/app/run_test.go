package app

import (
	"testing"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/runtime"
	"github.com/kong/koda/internal/trust"
)

func TestRunExecutionPlanZeroValue(t *testing.T) {
	var p RunExecutionPlan
	if p.Config.ProjectRoot != "" {
		t.Error("zero-value RunExecutionPlan should have empty ProjectRoot")
	}
	if p.Assets.Source != "" {
		t.Error("zero-value RunExecutionPlan should have empty Assets.Source")
	}
}

func TestRunExecutionPlanCarriesResolvedDecisions(t *testing.T) {
	p := RunExecutionPlan{
		Config: ResolvedConfig{
			ProjectRoot: "/workspace/my-plugin",
			Gateway:     GatewayInput{Edition: "enterprise", Version: "3.9.1.0"},
		},
		Assets: assets.AssetsResolution{
			Source: assets.SourcePongo,
			Reason: "default for released version",
		},
		Trust: trust.TrustResolution{Enabled: false},
		Runtime: runtime.RuntimeSpec{
			Edition:  "enterprise",
			Postgres: true,
		},
	}

	if p.Config.ProjectRoot != "/workspace/my-plugin" {
		t.Errorf("ProjectRoot = %q, want %q", p.Config.ProjectRoot, "/workspace/my-plugin")
	}
	if p.Assets.Source != assets.SourcePongo {
		t.Errorf("Assets.Source = %q, want pongo", p.Assets.Source)
	}
	if !p.Runtime.Postgres {
		t.Error("Runtime.Postgres should be true")
	}
}

func TestDoctorExecutionPlanZeroValue(t *testing.T) {
	var p DoctorExecutionPlan
	if p.kv != nil {
		t.Error("zero-value DoctorExecutionPlan should have nil kv")
	}
	if p.env != nil {
		t.Error("zero-value DoctorExecutionPlan should have nil env")
	}
}
