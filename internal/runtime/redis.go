package runtime

import "context"

// The redis methods below delegate to e.svc (ServiceExecutor).
// The actual logic lives in service_executor.go.

func (e *Environment) startRedis(ctx context.Context) error {
	return e.svc.StartRedis(ctx)
}
