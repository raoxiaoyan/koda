package runtime

import "testing"

func TestExecutorAccessorsWrapEnvironment(t *testing.T) {
	env := &Environment{ns: Namespace{Base: "koda-test"}}

	if env.Networks().env != env {
		t.Fatal("networks accessor should retain the environment")
	}
	if env.Volumes().env != env {
		t.Fatal("volumes accessor should retain the environment")
	}
	if env.Services().env != env {
		t.Fatal("services accessor should retain the environment")
	}
	if env.Images().env != env {
		t.Fatal("images accessor should retain the environment")
	}
	if env.Operations().env != env {
		t.Fatal("operations accessor should retain the environment")
	}
}

func TestVolumeExecutorResourceNamesMatchNamespace(t *testing.T) {
	env := &Environment{ns: Namespace{Base: "koda-test"}}
	volumes := env.Volumes()

	if got, want := volumes.runtimeVolumeName(), "koda-test-servroot-data"; got != want {
		t.Fatalf("runtimeVolumeName() = %q, want %q", got, want)
	}
	if got, want := volumes.assetsVolumeName(), "koda-test-assets-data"; got != want {
		t.Fatalf("assetsVolumeName() = %q, want %q", got, want)
	}
}
