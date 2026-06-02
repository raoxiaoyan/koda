package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/buildinfo"
	"github.com/kong/koda/internal/log"
)

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Generate koda.yaml and test scaffolding in the current directory",
		RunE: func(cmd *cobra.Command, _ []string) error {
			projectPath, _ := os.Getwd()
			if flagProject != "" {
				projectPath = flagProject
			}
			configPath := filepath.Join(projectPath, "koda.yaml")
			if _, err := os.Stat(configPath); err == nil {
				log.Warnf("koda.yaml already exists at %s — skipping", configPath)
				return nil
			}
			content := `version: "2.0"
project: "my-kong-plugin"

gateway:
  version: "3.9.0"
  # edition is optional; 3-part versions infer oss, 4-part versions infer enterprise.
  # edition: "oss"
  # image: "kong-ee:local"
  # license_path: "./license.json"

# Where to materialize the /kong test-asset tree. Leave unset to let koda
# pick the best source automatically (pongo for released versions, local for
# dev / dev-ee aliases). See README "Spec assets and cache" for the full
# priority list, and docs/design/assets-simplification.md for the local
# behaviour matrix.
# assets: "pongo@master"   # registry | pongo[@ref] | local[@ref]
# assets_path: "../kong"   # local Kong checkout path (local source only)

services:
  postgres: true

plugins:
  - name: "my-plugin"
    type: "lua"
    path: "."

test:
  spec_dir: "spec"

output:
  junit_path: "test-results/junit.xml"
`
			if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
				return fmt.Errorf("writing koda.yaml: %w", err)
			}
			log.Success("Created koda.yaml", "path", configPath)

			// Add .koda/vendor to .gitignore
			gitignorePath := filepath.Join(projectPath, ".gitignore")
			if data, err := os.ReadFile(gitignorePath); err == nil {
				if !strings.Contains(string(data), ".koda/vendor") {
					f, err := os.OpenFile(gitignorePath, os.O_APPEND|os.O_WRONLY, 0644)
					if err == nil {
						fmt.Fprintln(f, "\n# koda vendor directory (busted + test deps)")
						fmt.Fprintln(f, ".koda/vendor/")
						f.Close()
						log.Success("Added .koda/vendor/ to .gitignore")
					}
				}
			}

			// Create spec/ directory if missing
			specDir := filepath.Join(projectPath, "spec")
			if _, err := os.Stat(specDir); os.IsNotExist(err) {
				os.MkdirAll(specDir, 0755) //nolint:errcheck
				log.Success("Created spec/")
			}
			log.Infof("Run 'koda doctor' to verify your environment")
			return nil
		},
	}
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print koda version",
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Printf("koda %s\n", buildinfo.Version)
			if buildinfo.Commit != "" {
				fmt.Printf("commit %s\n", buildinfo.Commit)
			}
			if buildinfo.BuildDate != "" {
				fmt.Printf("built %s\n", buildinfo.BuildDate)
			}
			fmt.Println(buildinfo.Description)
			fmt.Println(buildinfo.RepositoryURL())
		},
	}
}
