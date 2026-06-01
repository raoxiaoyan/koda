package runtime

import (
	"strings"
	"testing"

	"github.com/docker/docker/api/types/mount"
	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/pluginserver"
)

func TestRuntimeInitScriptCreatesDefaultErrorLog(t *testing.T) {
	script := runtimeInitScript()
	if !strings.Contains(script, "touch "+defaultErrorLogPath) {
		t.Fatalf("runtime init script must create %s; got %q", defaultErrorLogPath, script)
	}
}

func TestTailMountsUseOnlyRuntimeVolume(t *testing.T) {
	env := &Environment{
		ns: Namespace{Base: "koda-" + buildinfo.BuildSpec + "-tail-ee-3.9.1.2"},
	}

	mounts := env.tailMounts()
	if len(mounts) != 1 {
		t.Fatalf("tail mounts = %d, want 1", len(mounts))
	}
	if mounts[0].Type != mount.TypeVolume {
		t.Fatalf("tail mount type = %q, want %q", mounts[0].Type, mount.TypeVolume)
	}
	if mounts[0].Source != env.runtimeVolumeName() {
		t.Fatalf("tail mount source = %q, want %q", mounts[0].Source, env.runtimeVolumeName())
	}
	if mounts[0].Target != defaultKongPrefix {
		t.Fatalf("tail mount target = %q, want %q", mounts[0].Target, defaultKongPrefix)
	}
}

func TestTailMountsIncludePluginLogVolumeForGoPlugins(t *testing.T) {
	env := &Environment{
		ns:  Namespace{Base: "koda-" + buildinfo.BuildSpec + "-tail-go-ee-3.9.1.2"},
		cfg: &config.ProjectConfig{Plugins: []config.PluginConfig{{Name: "go-hello", Type: "go"}}},
	}

	mounts := env.tailMounts()
	if len(mounts) != 2 {
		t.Fatalf("tail mounts = %d, want 2", len(mounts))
	}
	if mounts[1].Type != mount.TypeVolume || mounts[1].Source != env.pluginLogVolumeName() || mounts[1].Target != pluginserver.LogDir {
		t.Fatalf("unexpected plugin log mount: %+v", mounts[1])
	}
}
