package assets

import (
	"archive/tar"
	"context"
	"fmt"
	"io"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	dockerclient "github.com/docker/docker/client"
)

// RegistryProvider materializes assets from a pre-built test-assets registry
// image (defaults to `kong/kong-test-assets:<version>`). It pulls the image if
// needed, then copies /kong out into the cache.
type RegistryProvider struct {
	cache       *Cache
	kongVersion string
	imageRef    string
	selector    Selector

	// extractor pulls /kong out of the image as a tar stream. Default impl
	// uses Docker; overridable for tests.
	extractor func(ctx context.Context, imageRef string) (io.ReadCloser, error)
}

// NewRegistryProvider builds a provider for kong/kong-test-assets:<version>.
// Pass imageRef override "" to use the conventional name.
func NewRegistryProvider(cli *dockerclient.Client, cache *Cache, kongVersion, imageRef string) *RegistryProvider {
	if imageRef == "" {
		imageRef = fmt.Sprintf("kong/kong-test-assets:%s", kongVersion)
	}
	p := &RegistryProvider{
		cache:       cache,
		kongVersion: kongVersion,
		imageRef:    imageRef,
		selector:    DefaultSelector(),
	}
	p.extractor = func(ctx context.Context, ref string) (io.ReadCloser, error) {
		return dockerExtractKong(ctx, cli, ref)
	}
	return p
}

// Describe returns the cache key.
func (p *RegistryProvider) Describe() Descriptor {
	return Descriptor{Source: SourceRegistry, KongVersion: p.kongVersion, Ref: p.imageRef}
}

// Materialize ensures /kong from the image is unpacked into the cache.
func (p *RegistryProvider) Materialize(ctx context.Context) (string, error) {
	d := p.Describe()
	if p.cache.Has(d) {
		return p.cache.KongDir(d), nil
	}

	rc, err := p.extractor(ctx, p.imageRef)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	kongDir, err := p.cache.Prepare(d)
	if err != nil {
		return "", err
	}

	// CopyFromContainer puts everything under a top-level "kong/" entry.
	count, err := ExtractTar(tar.NewReader(rc), kongDir, StripPrefix("kong/"), p.selector)
	if err != nil {
		return "", err
	}
	if count == 0 {
		return "", fmt.Errorf("image %s did not contain expected /kong tree", p.imageRef)
	}

	if err := p.cache.WriteMeta(d); err != nil {
		return "", err
	}
	return kongDir, nil
}

// dockerExtractKong pulls the image (if missing), creates a temporary stopped
// container, exports /kong via docker cp, and removes the container.
func dockerExtractKong(ctx context.Context, cli *dockerclient.Client, ref string) (io.ReadCloser, error) {
	if _, _, err := cli.ImageInspectWithRaw(ctx, ref); err != nil {
		reader, perr := cli.ImagePull(ctx, ref, image.PullOptions{})
		if perr != nil {
			return nil, fmt.Errorf("pull %s: %w", ref, perr)
		}
		// Drain pull response so the registry actually completes the layer copy.
		if _, derr := io.Copy(io.Discard, reader); derr != nil {
			reader.Close()
			return nil, fmt.Errorf("draining pull %s: %w", ref, derr)
		}
		reader.Close()
	}

	resp, err := cli.ContainerCreate(ctx, &container.Config{
		Image:      ref,
		Entrypoint: []string{"/bin/sh"},
		Cmd:        []string{"-c", "exit 0"},
	}, nil, nil, nil, "")
	if err != nil {
		return nil, fmt.Errorf("create assets container from %s: %w", ref, err)
	}

	streamRC, _, err := cli.CopyFromContainer(ctx, resp.ID, "/kong")
	if err != nil {
		_ = cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true})
		return nil, fmt.Errorf("docker cp %s:/kong: %w", ref, err)
	}

	// Return a ReadCloser that removes the container when closed.
	return &containerBackedReader{
		ReadCloser: streamRC,
		cleanup: func() {
			_ = cli.ContainerRemove(context.Background(), resp.ID, container.RemoveOptions{Force: true})
		},
	}, nil
}

type containerBackedReader struct {
	io.ReadCloser
	cleanup func()
	done    bool
}

func (r *containerBackedReader) Close() error {
	err := r.ReadCloser.Close()
	if !r.done && r.cleanup != nil {
		r.done = true
		r.cleanup()
	}
	return err
}
