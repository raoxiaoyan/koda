package assets

import "strings"

type ResolveInput struct {
	Source                   string
	Ref                      string
	Path                     string
	IsDevEE                  bool
	IsDevAlias               bool
	Edition                  Edition
	ProjectPath              string
	DevelopmentImageRevision string
}

type Resolution struct {
	Source Source
	Mode   LocalMode
	Ref    string
	Path   string
	Reason string
}

func Resolve(in ResolveInput) Resolution {
	result := DetectSource(DetectInput{
		Source:      strings.TrimSpace(in.Source),
		Ref:         strings.TrimSpace(in.Ref),
		Path:        strings.TrimSpace(in.Path),
		IsDevEE:     in.IsDevEE,
		IsDevAlias:  in.IsDevAlias,
		Edition:     in.Edition,
		ProjectPath: in.ProjectPath,
	})

	resolved := Resolution{
		Source: result.Source,
		Mode:   result.Mode,
		Ref:    strings.TrimSpace(in.Ref),
		Path:   strings.TrimSpace(in.Path),
		Reason: result.Reason,
	}
	if resolved.Path == "" {
		resolved.Path = result.AutoPath
	}
	if resolved.Source == SourceLocal && resolved.Ref == "" && resolved.Mode != ModeLive {
		resolved.Ref = strings.TrimSpace(in.DevelopmentImageRevision)
	}
	return resolved
}
