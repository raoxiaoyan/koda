package runtime

import (
	"context"

	dockerclient "github.com/docker/docker/client"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

type NetworkExecutor struct {
	cli *dockerclient.Client
	ns  Namespace
}

type VolumeExecutor struct {
	cli             *dockerclient.Client
	ns              Namespace
	env             *Environment
	removeContainer func(context.Context, string) error
	services        *ServiceExecutor
}

type ServiceExecutor struct {
	cli                *dockerclient.Client
	ns                 Namespace
	kv                 *versions.KongVersion
	cfg                *config.ProjectConfig
	images             *ImageExecutor
	removeContainer    func(context.Context, string) error
	fetchContainerLogs func(string) string
}

type ImageExecutor struct {
	cli *dockerclient.Client
}

type OperationExecutor struct {
	cli     *dockerclient.Client
	ns      Namespace
	kv      *versions.KongVersion
	cfg     *config.ProjectConfig
	volumes *VolumeExecutor
}

func (e *Environment) Networks() *NetworkExecutor {
	return &NetworkExecutor{cli: e.cli, ns: e.ns}
}

func (e *Environment) Volumes() *VolumeExecutor {
	services := e.Services()
	return &VolumeExecutor{
		cli:             e.cli,
		ns:              e.ns,
		env:             e,
		removeContainer: e.removeContainer,
		services:        services,
	}
}

func (e *Environment) Services() *ServiceExecutor {
	return &ServiceExecutor{
		cli:                e.cli,
		ns:                 e.ns,
		kv:                 e.kv,
		cfg:                e.cfg,
		images:             e.Images(),
		removeContainer:    e.removeContainer,
		fetchContainerLogs: e.fetchContainerLogs,
	}
}

func (e *Environment) Images() *ImageExecutor {
	return &ImageExecutor{cli: e.cli}
}

func (e *Environment) Operations() *OperationExecutor {
	volumes := e.Volumes()
	return &OperationExecutor{
		cli:     e.cli,
		ns:      e.ns,
		kv:      e.kv,
		cfg:     e.cfg,
		volumes: volumes,
	}
}
