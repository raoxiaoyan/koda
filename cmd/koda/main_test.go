package main

import (
	"testing"
)

// validateAssetsForBuild and warnInvalidAssetsForBuild were moved into
// BuildExecutionPlan.Execute in internal/app/build.go (PR5). The behaviour is
// now tested via internal/app/build_test.go.

func TestCurrentFlagsHonourGlobalVars(t *testing.T) {
	flagKongVersion = "3.9.0"
	flagEdition = "oss"
	flagProject = "/tmp/test-plugin"
	defer func() {
		flagKongVersion = ""
		flagEdition = ""
		flagProject = ""
	}()

	f := currentFlags()
	if f.KongVersion != "3.9.0" {
		t.Errorf("KongVersion = %q, want 3.9.0", f.KongVersion)
	}
	if f.Edition != "oss" {
		t.Errorf("Edition = %q, want oss", f.Edition)
	}
	if f.Project != "/tmp/test-plugin" {
		t.Errorf("Project = %q, want /tmp/test-plugin", f.Project)
	}
}
