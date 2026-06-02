package runtime

type NetworkExecutor struct {
	env *Environment
}

type VolumeExecutor struct {
	env *Environment
}

type ServiceExecutor struct {
	env *Environment
}

type ImageExecutor struct {
	env *Environment
}

type OperationExecutor struct {
	env *Environment
}

func (e *Environment) Networks() *NetworkExecutor {
	return &NetworkExecutor{env: e}
}

func (e *Environment) Volumes() *VolumeExecutor {
	return &VolumeExecutor{env: e}
}

func (e *Environment) Services() *ServiceExecutor {
	return &ServiceExecutor{env: e}
}

func (e *Environment) Images() *ImageExecutor {
	return &ImageExecutor{env: e}
}

func (e *Environment) Operations() *OperationExecutor {
	return &OperationExecutor{env: e}
}
