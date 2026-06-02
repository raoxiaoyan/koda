package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/log"
)

type ResolveInput struct {
	FlagProject      string
	FlagKongVersion  string
	FlagEdition      string
	FlagKongImage    string
	FlagAssets       string
	FlagAssetsPath   string
	FlagCustomCACert string

	EnvProject      string
	EnvKongImage    string
	EnvCustomCACert string
	EnvVersionsDir  string

	Cwd    string
	CwdErr error

	VersionsDirFinder func(string) (string, error)
}

type ResolvedConfig struct {
	ProjectPath string
	Config      *config.ProjectConfig
	ConfigMeta  config.LoadMetadata
	VersionsDir string
}

func ResolveConfig(in ResolveInput) (*ResolvedConfig, error) {
	cwd := in.Cwd
	cwdErr := in.CwdErr
	if cwd == "" && cwdErr == nil {
		cwd, cwdErr = os.Getwd()
	}

	projectPath := in.FlagProject
	if projectPath == "" {
		projectPath = in.EnvProject
	}
	if projectPath == "" {
		if cwdErr != nil {
			return nil, cwdErr
		}
		projectPath = cwd
	}

	absProjectPath, err := filepath.Abs(projectPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(absProjectPath); err != nil {
		return nil, fmt.Errorf("project directory %q not found: %w", absProjectPath, err)
	}

	allowCurrentDirConfigFallback := in.FlagProject == "" && in.EnvProject != "" && cwdErr == nil
	cfg, meta, err := LoadConfigWithFallback(absProjectPath, cwd, allowCurrentDirConfigFallback)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}

	if in.FlagProject == "" && in.EnvProject == "" && cfg.KodaProject != "" {
		if p, err := filepath.Abs(cfg.KodaProject); err == nil {
			if _, err := os.Stat(p); err == nil {
				absProjectPath = p
			} else {
				log.Warnf("koda.yaml koda_project %q not found, using %s", cfg.KodaProject, absProjectPath)
			}
		}
	}
	log.Debugf("Project: %s", absProjectPath)

	if envImage := strings.TrimSpace(in.EnvKongImage); envImage != "" && in.FlagKongImage == "" {
		cfg.Gateway.Image = envImage
	}

	customCACert := in.FlagCustomCACert
	if customCACert == "" {
		customCACert = in.EnvCustomCACert
	}

	config.ApplyFlags(cfg, in.FlagKongVersion, in.FlagEdition, in.FlagKongImage, customCACert, 0)
	if strings.TrimSpace(in.FlagAssets) != "" {
		if _, _, err := config.ParseAssetsShortcut(in.FlagAssets); err != nil {
			return nil, err
		}
	}
	if err := config.ApplyAssetsFlags(cfg, in.FlagAssets, in.FlagAssetsPath); err != nil {
		return nil, err
	}
	if err := config.ValidateAssetsSource(cfg.Assets.Source); err != nil {
		return nil, err
	}

	versionsDir := in.EnvVersionsDir
	if versionsDir == "" && cfg.KodaVersionsDir != "" {
		versionsDir = cfg.KodaVersionsDir
		log.Debugf("Versions dir from koda.yaml: %s", versionsDir)
	}
	if versionsDir == "" {
		if in.VersionsDirFinder == nil {
			return nil, fmt.Errorf("versions dir finder is not configured")
		}
		foundDir, err := in.VersionsDirFinder(absProjectPath)
		if err != nil {
			log.Debug("Versions dir not found on disk, using embedded versions registry")
			versionsDir = ""
		} else {
			versionsDir = foundDir
		}
	}

	return &ResolvedConfig{
		ProjectPath: absProjectPath,
		Config:      cfg,
		ConfigMeta:  meta,
		VersionsDir: versionsDir,
	}, nil
}

func LoadConfigWithFallback(projectPath, cwd string, allowCurrentDirFallback bool) (*config.ProjectConfig, config.LoadMetadata, error) {
	cfg, meta, err := config.Load(projectPath)
	if err != nil {
		return nil, meta, err
	}

	if !allowCurrentDirFallback || meta.ConfigFileFound || cwd == "" || cwd == projectPath {
		return cfg, meta, nil
	}

	fallbackCfg, fallbackMeta, err := config.Load(cwd)
	if err != nil {
		return nil, fallbackMeta, err
	}
	if fallbackMeta.ConfigFileFound {
		log.Debugf("No koda.yaml found under project path %s; using config from current directory %s", projectPath, cwd)
		return fallbackCfg, fallbackMeta, nil
	}

	return cfg, meta, nil
}
