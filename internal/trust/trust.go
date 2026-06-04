package trust

import "github.com/kong/koda/internal/cacert"

// TrustResolution is the fully-computed trust decision for one command lifecycle.
// It is produced once by Resolve and consumed by builder and runtime executors.
type TrustResolution struct {
	Enabled      bool
	ResolvedPath string
	Digest       string
	Build        BuildTrustSpec
	Run          RuntimeTrustSpec
	Reason       string
}

// BuildTrustSpec carries all custom CA inputs needed by the image builder.
// It is pre-computed so the builder executes a spec rather than re-interpreting config.
type BuildTrustSpec struct {
	ContextPath string            // filename inside Docker build context tar
	StagePath   string            // destination path inside Dockerfile build stage
	BuildArgs   map[string]string // Docker ARG values
	Labels      map[string]string // image identity labels (for cache invalidation)
	Content     []byte            // PEM bytes to include in build context
}

// RuntimeTrustSpec carries the mount and env configuration for a running container.
type RuntimeTrustSpec struct {
	Enabled   bool
	HostPath  string            // absolute path on host to bind-mount
	MountPath string            // container-side mount destination
	Env       map[string]string // SSL-related environment variables
}

// Resolve computes a TrustResolution from the resolved CA certificate path.
// path is expected to be an absolute path already resolved by internal/app.
// An empty path produces a disabled-but-valid resolution with no error.
func Resolve(path string) (TrustResolution, error) {
	resolved, err := cacert.ResolveOptional(path)
	if err != nil {
		return TrustResolution{}, err
	}
	if resolved == nil {
		return TrustResolution{
			Reason: "no custom CA certificate configured",
			Build:  disabledBuildSpec(),
		}, nil
	}
	return TrustResolution{
		Enabled:      true,
		ResolvedPath: resolved.HostPath,
		Digest:       resolved.SHA256,
		Reason:       "trust.custom_ca_cert",
		Build: BuildTrustSpec{
			ContextPath: cacert.BuildContextPath,
			StagePath:   cacert.BuildStagePath,
			BuildArgs: map[string]string{
				cacert.BuildArgEnabled: cacert.EnabledBuildArgValue,
				cacert.BuildArgSHA256:  resolved.SHA256,
			},
			Labels: map[string]string{
				cacert.ImageLabelSHA256: resolved.SHA256,
			},
			Content: resolved.Content,
		},
		Run: RuntimeTrustSpec{
			Enabled:   true,
			HostPath:  resolved.HostPath,
			MountPath: cacert.RuntimeMountPath,
			Env:       runtimeEnv(),
		},
	}, nil
}

func disabledBuildSpec() BuildTrustSpec {
	return BuildTrustSpec{
		BuildArgs: map[string]string{
			cacert.BuildArgEnabled: cacert.DisabledBuildArgValue,
			cacert.BuildArgSHA256:  "",
		},
		Labels: map[string]string{
			cacert.ImageLabelSHA256: "",
		},
	}
}

func runtimeEnv() map[string]string {
	keys := cacert.RuntimeEnvKeys()
	env := make(map[string]string, len(keys))
	for _, k := range keys {
		env[k] = cacert.RuntimeMountPath
	}
	return env
}
