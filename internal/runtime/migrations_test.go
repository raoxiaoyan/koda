package runtime

import (
	"testing"

	"github.com/docker/docker/api/types/mount"
	"github.com/kong/koda/internal/buildinfo"
)

func TestMigrationMountsIncludeAssetsVolume(t *testing.T) {
	env := &Environment{
		ns:        Namespace{Base: "koda-" + buildinfo.BuildSpec + "-migrate-ee-3.9.1.2"},
		assetsDir: "/tmp/koda-assets",
	}

	mounts := env.migrationMounts()
	if len(mounts) != 2 {
		t.Fatalf("migration mounts = %d, want 2", len(mounts))
	}
	if mounts[0].Type != mount.TypeVolume || mounts[0].Source != env.runtimeVolumeName() || mounts[0].Target != defaultKongPrefix {
		t.Fatalf("unexpected runtime mount: %+v", mounts[0])
	}
	if mounts[1].Type != mount.TypeVolume || mounts[1].Source != env.assetsVolumeName() || mounts[1].Target != "/kong" || !mounts[1].ReadOnly {
		t.Fatalf("unexpected assets mount: %+v", mounts[1])
	}
}
