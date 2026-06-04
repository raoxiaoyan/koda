package runtime

import "context"

// The postgres methods below delegate to e.svc (ServiceExecutor).
// The actual logic lives in service_executor.go.

func (e *Environment) startPostgres(ctx context.Context) error {
	return e.svc.StartPostgres(ctx)
}

func (e *Environment) runMigrations(ctx context.Context) error {
	return e.svc.RunMigrations(ctx)
}
