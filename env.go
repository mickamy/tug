package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/mickamy/tug/internal/compose"
	"github.com/mickamy/tug/internal/config"
	"github.com/mickamy/tug/internal/exec"
	"github.com/mickamy/tug/internal/merge"
)

const (
	tugDir       = ".tug"
	mergedPath   = ".tug/compose.yaml" // merged snapshots written by older versions
	overridePath = ".tug/override.yaml"
)

type env struct {
	cfg    config.Config
	runner exec.Runner
	files  []string
	name   string
	active bool
	// globals is passed to every Compose invocation, including config and ps.
	globals []string
}

func configure(ctx context.Context, flags globalFlags, useActive bool) (env, error) {
	cfg, err := config.LoadDefault()
	if err != nil {
		return env{}, fmt.Errorf("loading config: %w", err)
	}
	var state struct {
		Files []string `yaml:"x-tug-files"`   //nolint:tagliatelle // Compose extensions require x-.
		Name  string   `yaml:"x-tug-project"` //nolint:tagliatelle // Compose extensions require x-.
	}
	active := useActive && tugActive()
	if active {
		data, err := os.ReadFile(overridePath)
		if err != nil {
			return env{}, fmt.Errorf("reading active override: %w", err)
		}
		if err := yaml.Unmarshal(data, &state); err != nil {
			return env{}, fmt.Errorf("reading active compose files: %w", err)
		}
	}
	files, err := composeFiles(flags, active, state.Files)
	if err != nil {
		return env{}, err
	}
	name, err := projectName(ctx, flags, files)
	if err != nil {
		return env{}, err
	}
	globals := slices.Clone(flags.passthrough)
	if flags.projectName == "" {
		globals = append(globals, "-p", name)
	}
	active = active && (state.Name == "" || state.Name == name)
	return env{cfg: cfg, runner: exec.New(cfg), files: files, name: name, active: active, globals: globals}, nil
}

func composeFiles(flags globalFlags, active bool, savedFiles []string) ([]string, error) {
	if flags.composeFile == "" && len(flags.overrideFiles) == 0 && active {
		// Keep the original inputs so Compose can interpolate them with the final
		// project name even when a later command selects another explicit name.
		if len(savedFiles) > 0 {
			return savedFiles, nil
		}
		if _, err := os.Stat(mergedPath); err == nil {
			return []string{mergedPath}, nil
		}
	}

	base := flags.composeFile
	if base == "" {
		var err error
		base, err = compose.FindComposeFile(filepath.Clean(flags.projectDir))
		if err != nil {
			return nil, fmt.Errorf("finding compose file: %w", err)
		}
	}
	return append([]string{base}, flags.overrideFiles...), nil
}

func (e env) composeArgs(active bool) []string {
	args := slices.Clone(e.globals)
	for _, f := range e.files {
		args = append(args, "-f", f)
	}
	if active {
		args = append(args, "-f", overridePath)
	}
	return args
}

func (e env) project(ctx context.Context) (compose.Project, error) {
	// Classify even inactive profiles so the override is usable when the
	// caller selects a profile on a later command.
	globals := append(slices.Clone(e.globals), "--profile", "*")
	data, err := merge.Compose(ctx, e.runner, globals, e.files...)
	if err != nil {
		return compose.Project{}, fmt.Errorf("resolving services: %w", err)
	}
	proj, err := compose.ParseBytes(data)
	if err != nil {
		return compose.Project{}, fmt.Errorf("parsing resolved compose project: %w", err)
	}
	proj.Name = e.name
	return proj, nil
}

func tugActive() bool {
	_, err := os.Stat(overridePath)
	return err == nil
}

// Publish the file list and its matching routing labels together.
func writeOverride(data []byte) error {
	f, err := os.CreateTemp(tugDir, "override-*.yaml")
	if err != nil {
		return fmt.Errorf("creating override: %w", err)
	}
	defer os.Remove(f.Name()) //nolint:errcheck // renamed on success
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("writing override: %w", err)
	}
	if err := os.Rename(f.Name(), overridePath); err != nil {
		return fmt.Errorf("publishing override: %w", err)
	}
	return nil
}
