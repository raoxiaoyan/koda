package builder

import "github.com/kong/koda/internal/trust"

type ImageSpec struct {
	BaseImage       string
	ResolvedVersion string
	Edition         string
	TestImage       string
	DockerfilePath  string
	Trust           trust.BuildSpec
}

func NewImageSpec(baseImage, resolvedVersion, edition, testImage, dockerfilePath string, trustResolution *trust.Resolution) ImageSpec {
	buildTrust := trust.BuildSpec{}
	if trustResolution != nil {
		buildTrust = trustResolution.Build
	}
	return ImageSpec{
		BaseImage:       baseImage,
		ResolvedVersion: resolvedVersion,
		Edition:         edition,
		TestImage:       testImage,
		DockerfilePath:  dockerfilePath,
		Trust:           buildTrust,
	}
}
