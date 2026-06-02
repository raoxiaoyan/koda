package runtime

import "testing"

func TestExecutorAccessorsWrapEnvironment(t *testing.T) {
	env := &Environment{ns: Namespace{Base: "koda-test"}}

	if env.Networks().ns != env.ns {
		t.Fatal("networks accessor should retain the namespace")
	}
	if env.Volumes().ns != env.ns {
		t.Fatal("volumes accessor should retain the namespace")
	}
	if env.Services().ns != env.ns {
		t.Fatal("services accessor should retain the namespace")
	}
	if env.Images().cli != env.cli {
		t.Fatal("images accessor should retain the docker client")
	}
	if env.Operations().ns != env.ns {
		t.Fatal("operations accessor should retain the namespace")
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
