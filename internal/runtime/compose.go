package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/kong/koda/internal/log"
	"gopkg.in/yaml.v3"
)

func (e *Environment) startCustomServices(ctx context.Context, projectPath string) error {
	if len(e.cfg.Services.CustomCompose) == 0 {
		return nil
	}

	log.Step("Starting compose custom services (%d)", len(e.cfg.Services.CustomCompose))
	if err := e.startComposeCustomServices(ctx, projectPath); err != nil {
		return err
	}
	return nil
}

func (e *Environment) startComposeCustomServices(ctx context.Context, projectPath string) error {
	composeFile, err := e.writeCustomComposeFile(projectPath)
	if err != nil {
		return err
	}
	defer os.Remove(composeFile)

	cmd := exec.CommandContext(ctx, "docker", "compose", "-f", composeFile, "--project-name", e.composeProjectName(), "up", "-d", "--wait")
	cmd.Env = append(os.Environ(),
		"KODA_PROJECT="+projectPath,
		"NETWORK_NAME="+e.ns.NetworkName(),
	)
	output, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(output))
	if trimmed != "" {
		log.Debugf("docker compose output:\n%s", trimmed)
	}
	if err != nil {
		if trimmed == "" {
			return fmt.Errorf("docker compose up: %w", err)
		}
		return fmt.Errorf("docker compose up: %w\n%s", err, trimmed)
	}
	return nil
}

func (e *Environment) composeProjectName() string {
	replacer := strings.NewReplacer(".", "-", "/", "-", " ", "-")
	return replacer.Replace(strings.ToLower(e.ns.Base))
}

func (e *Environment) writeCustomComposeFile(projectPath string) (string, error) {
	spec, err := e.customComposeSpec(projectPath)
	if err != nil {
		return "", err
	}

	contents, err := yaml.Marshal(spec)
	if err != nil {
		return "", fmt.Errorf("encoding custom compose file: %w", err)
	}

	file, err := os.CreateTemp("", "koda-custom-compose-*.yaml")
	if err != nil {
		return "", fmt.Errorf("creating custom compose file: %w", err)
	}
	defer file.Close()

	if _, err := file.Write(contents); err != nil {
		return "", fmt.Errorf("writing custom compose file: %w", err)
	}
	return file.Name(), nil
}

func (e *Environment) customComposeSpec(projectPath string) (map[string]any, error) {
	services := map[string]any{}
	networks := map[string]any{}
	serviceNames := make([]string, 0, len(e.cfg.Services.CustomCompose))
	for name := range e.cfg.Services.CustomCompose {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	for _, serviceName := range serviceNames {
		rawService, ok := e.cfg.Services.CustomCompose[serviceName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("services.custom.%s must be a mapping", serviceName)
		}
		service := cloneComposeValue(rawService).(map[string]any)
		normalizedNetworks, err := e.normalizeComposeServiceNetworks(projectPath, service)
		if err != nil {
			return nil, fmt.Errorf("services.custom.%s.networks: %w", serviceName, err)
		}
		service["networks"] = normalizedNetworks
		registerComposeNetworks(networks, normalizedNetworks)
		services[serviceName] = service
	}

	spec := map[string]any{"services": services}
	if len(networks) > 0 {
		spec["networks"] = networks
	}
	return spec, nil
}

func (e *Environment) normalizeComposeServiceNetworks(projectPath string, service map[string]any) (any, error) {
	vars := map[string]string{"NETWORK_NAME": e.ns.NetworkName()}
	raw, ok := service["networks"]
	if !ok || raw == nil {
		return []any{e.ns.NetworkName()}, nil
	}

	switch typed := raw.(type) {
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			name, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("network entries must be strings")
			}
			out = append(out, expandCustomServiceValue(projectPath, vars, name))
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[expandCustomServiceValue(projectPath, vars, key)] = value
		}
		return out, nil
	default:
		return nil, fmt.Errorf("must be a list or mapping")
	}
}

func registerComposeNetworks(networks map[string]any, normalized any) {
	add := func(name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if _, exists := networks[name]; exists {
			return
		}
		networks[name] = map[string]any{
			"external": true,
			"name":     name,
		}
	}

	switch typed := normalized.(type) {
	case []any:
		for _, item := range typed {
			if name, ok := item.(string); ok {
				add(name)
			}
		}
	case map[string]any:
		for key := range typed {
			add(key)
		}
	}
}

func cloneComposeValue(raw any) any {
	switch typed := raw.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[key] = cloneComposeValue(value)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, value := range typed {
			out[i] = cloneComposeValue(value)
		}
		return out
	default:
		return raw
	}
}

func expandCustomServiceValue(projectPath string, vars map[string]string, value string) string {
	return os.Expand(value, func(key string) string {
		switch key {
		case "PWD", "KODA_PROJECT":
			return projectPath
		}
		if vars != nil {
			if resolved, ok := vars[key]; ok {
				return resolved
			}
		}
		return os.Getenv(key)
	})
}
