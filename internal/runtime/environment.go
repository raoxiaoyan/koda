package runtime

import (
	"context"
	"fmt"
	"time"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/builder"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/trust"
	"github.com/kong/koda/internal/versions"
)

// Environment manages the lifecycle of one Koda test environment.
type Environment struct {
	cli         *dockerclient.Client
	ns          Namespace
	kv          *versions.KongVersion
	spec        RuntimeSpec
	uid         ResolvedUID
	timeout     time.Duration
	versionsDir string // path to koda's versions/ directory
	// project is the absolute plugin project root. Kept on the struct so
	// helpers that decide configuration based on neighbouring directories
	// (e.g. auto-detecting a sibling kong/kong-ee checkout) do not need it
	// threaded through every call.
	project string

	testImageRef string
	assetsDir    string                  // host directory materialized by internal/assets, mounted at /kong
	assetsRes    assets.AssetsResolution // pre-computed assets decision from internal/app
	trust        trust.TrustResolution

	vol VolumeExecutor    // manages servroot volume lifecycle
	svc ServiceExecutor   // manages postgres and compose service lifecycle
	op  OperationExecutor // executes test / shell / tail operations
}

const defaultKongPrefix = "/kong/servroot"

// NewEnvironment creates an Environment. Call Up() to start containers.
// projectPath is the absolute plugin project root; pass "" if unknown.
func NewEnvironment(
	cli *dockerclient.Client,
	ns Namespace,
	kv *versions.KongVersion,
	spec RuntimeSpec,
	versionsDir string,
	projectPath string,
	trustRes trust.TrustResolution,
	assetsRes assets.AssetsResolution,
) (*Environment, error) {
	timeout := 120 * time.Second
	if d, err := time.ParseDuration(spec.HealthTimeout); err == nil {
		timeout = d
	}
	testImageRef := ""
	if kv != nil {
		testImageRef = builder.TestImageTag(spec.Edition, kv.Version)
	}
	vol := NewVolumeExecutor(cli, ns, testImageRef)
	svc := NewServiceExecutor(cli, ns, kv, spec, trustRes, testImageRef, vol)
	op := NewOperationExecutor(cli, ns, kv, spec, trustRes, testImageRef, vol)
	return &Environment{
		cli:          cli,
		ns:           ns,
		kv:           kv,
		spec:         spec,
		uid:          ResolveUID(spec.UID, spec.GID),
		timeout:      timeout,
		versionsDir:  versionsDir,
		project:      projectPath,
		trust:        trustRes,
		assetsRes:    assetsRes,
		testImageRef: testImageRef,
		vol:          vol,
		svc:          svc,
		op:           op,
	}, nil
}

// ── Lifecycle ──────────────────────────────────────────────────────────────

// Up starts Postgres, ensures the test image exists, and runs migrations.
// Use 'koda build --force' before 'koda up' when you need a rebuild.
func (e *Environment) Up(ctx context.Context, projectPath string) error {
	log.Info("Starting environment", "kong", e.kv.Version, "edition", e.spec.Edition)
	log.Debugf("Namespace: %s", e.ns.Base)
	log.Debugf("Host UID:GID: %s", e.uid)
	// EE pre-flight
	if e.spec.Edition == "enterprise" {
		if err := e.checkEEPrereqs(); err != nil {
			return err
		}
	}

	// Network
	log.Step("Creating isolated network %s", e.ns.NetworkName())
	if _, err := EnsureNetwork(ctx, e.cli, e.ns); err != nil {
		return err
	}

	// PostgreSQL
	if e.spec.Postgres {
		log.Step("Starting PostgreSQL (%s)", e.kv.PostgresImage())
		if err := e.startPostgres(ctx); err != nil {
			return fmt.Errorf("postgres: %w", err)
		}
		log.Step("Waiting for PostgreSQL (timeout: %s)", e.timeout)
		if err := WaitForContainer(ctx, e.cli, e.ns.ContainerName("postgres"), e.timeout); err != nil {
			return fmt.Errorf("postgres health: %w", err)
		}
		log.Success("PostgreSQL is ready")
	}

	// Redis
	if e.spec.Redis {
		log.Step("Starting Redis (%s)", e.kv.RedisImage())
		if err := e.startRedis(ctx); err != nil {
			return fmt.Errorf("redis: %w", err)
		}
		log.Step("Waiting for Redis (timeout: %s)", e.timeout)
		if err := WaitForContainer(ctx, e.cli, e.ns.ContainerName("redis"), e.timeout); err != nil {
			return fmt.Errorf("redis health: %w", err)
		}
		log.Success("Redis is ready")
	}

	if err := e.startCustomServices(ctx, projectPath); err != nil {
		return fmt.Errorf("custom services: %w", err)
	}

	// Test image build.
	baseImg := e.baseImage()
	if baseImg == "" {
		return fmt.Errorf("no %s image configured for Kong %s", e.spec.Edition, e.kv.Version)
	}
	log.Step("Pulling base Kong image %s", baseImg)
	if err := e.pullImage(ctx, baseImg); err != nil {
		return fmt.Errorf("pulling %s: %w", baseImg, err)
	}

	testImg := e.ResolveTestImage()

	// Materialize spec assets to a host cache directory; bind-mounted later.
	if err := e.ensureAssets(ctx); err != nil {
		return fmt.Errorf("preparing test assets: %w", err)
	}

	// Resolve or export the Dockerfile for the current version.
	// Priority: versions/{version}/Dockerfile.test > embedded Dockerfile.test
	dockerfilePath := e.ensureDockerfile(false)

	if err := builder.EnsureTestImage(ctx, e.cli, builder.ImageSpec{
		BaseImage:      baseImg,
		TestImage:      testImg,
		DockerfilePath: dockerfilePath,
		Trust:          e.trust.Build,
	}); err != nil {
		return fmt.Errorf("building test image: %w", err)
	}

	log.Step("Resetting Kong runtime volume %s", e.runtimeVolumeName())
	if err := e.clearRuntimeVolume(ctx); err != nil {
		return fmt.Errorf("runtime volume: %w", err)
	}

	// Migrations
	if e.spec.Postgres && e.kv.Migrations.BootstrapRequired {
		log.Step("Running Kong migrations bootstrap")
		if err := e.runMigrations(ctx); err != nil {
			return fmt.Errorf("migrations: %w", err)
		}
		log.Success("Migrations complete")
	}

	log.Success("Environment ready", "kong", e.kv.Version)
	return nil
}

// AssetsResolution returns the pre-computed assets decision for this environment.
func (e *Environment) AssetsResolution() assets.AssetsResolution {
	return e.assetsRes
}

// Down removes all containers and the network. No files left on host.
// The test image (koda-<spec>-<edition>:<kong-version>) is preserved in Docker's image cache.
func (e *Environment) Down(ctx context.Context) error {
	log.Info("Tearing down", "ns", e.ns.Base)
	removed, err := e.removeNamespaceContainers(ctx)
	if err != nil {
		log.Warnf("Could not fully remove namespace containers: %v", err)
	}
	for _, name := range removed {
		log.Step("Removed %s", name)
	}
	if err := RemoveNetwork(ctx, e.cli, e.ns); err != nil {
		log.Warnf("Could not remove network: %v", err)
	} else {
		log.Step("Removed network %s", e.ns.NetworkName())
	}
	removedVolumes, err := e.removeNamespaceVolumes(ctx)
	if err != nil {
		log.Warnf("Could not fully remove namespace volumes: %v", err)
	}
	for _, name := range removedVolumes {
		log.Step("Removed volume %s", name)
	}
	log.Success("Environment cleaned up")
	return nil
}
