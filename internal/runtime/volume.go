package runtime

import "context"

// The volume management methods below delegate to e.vol (VolumeExecutor).
// The actual logic lives in volume_executor.go.

func (e *Environment) runtimeVolumeName() string { return e.vol.VolumeName() }

func (e *Environment) ensureRuntimeVolume(ctx context.Context) error {
	return e.vol.ensureVolume(ctx)
}

func (e *Environment) prepareRuntimeVolume(ctx context.Context) error {
	return e.vol.Prepare(ctx)
}

func (e *Environment) removeRuntimeVolume(ctx context.Context) error {
	return e.vol.Remove(ctx)
}

func (e *Environment) clearRuntimeVolume(ctx context.Context) error {
	return e.vol.Clear(ctx)
}

func (e *Environment) runRuntimeHelper(ctx context.Context, name string, cmd []string) error {
	return e.vol.runHelper(ctx, name, cmd)
}
