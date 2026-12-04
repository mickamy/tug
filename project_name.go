package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/template"
	"gopkg.in/yaml.v3"
)

func projectName(ctx context.Context, flags globalFlags, files []string) (string, error) {
	if flags.projectName != "" {
		return explicitName(flags.projectName)
	}
	if name := os.Getenv("COMPOSE_PROJECT_NAME"); name != "" {
		return explicitName(name)
	}
	dir := flags.projectDir
	if dir == "" {
		dir = filepath.Dir(files[0])
	}
	env, err := projectEnvironment(dir, flags.envFiles)
	if err != nil {
		return "", err
	}
	if name := env["COMPOSE_PROJECT_NAME"]; name != "" {
		return explicitName(name)
	}
	name, err := composeName(files, env)
	if err != nil {
		return "", err
	}
	if len(files) == 1 && files[0] == mergedPath && name != "" {
		// A legacy snapshot contains Compose's already resolved name.
		return name, nil
	}
	return worktreeProjectName(ctx, dir, name)
}

func explicitName(name string) (string, error) {
	if name == "" || normalizeProjectName(name) != name {
		return "", fmt.Errorf("invalid Compose project name %q", name)
	}
	return name, nil
}

func projectEnvironment(dir string, files []string) (map[string]string, error) {
	env := make(map[string]string)
	for _, entry := range os.Environ() {
		k, v, _ := strings.Cut(entry, "=")
		env[k] = v
	}
	if len(files) == 0 && os.Getenv("COMPOSE_ENV_FILES") != "" {
		files = strings.Split(os.Getenv("COMPOSE_ENV_FILES"), ",")
	}
	if len(files) == 0 {
		disabled := false
		if v, ok := os.LookupEnv("COMPOSE_DISABLE_ENV_FILE"); ok && v != "" {
			var err error
			disabled, err = strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("invalid COMPOSE_DISABLE_ENV_FILE: %w", err)
			}
		}
		if disabled {
			return env, nil
		}
		path := filepath.Join(dir, ".env")
		info, err := os.Stat(path) //nolint:gosec // project directory is selected by the CLI user
		if errors.Is(err, os.ErrNotExist) || (err == nil && info.IsDir()) {
			return env, nil
		}
		if err != nil {
			return nil, fmt.Errorf("checking project .env: %w", err)
		}
		files = []string{path}
	}
	values, err := dotenv.GetEnvFromFile(env, files)
	if err != nil {
		return nil, fmt.Errorf("loading Compose environment: %w", err)
	}
	for k, v := range values {
		if _, exists := env[k]; !exists {
			env[k] = v
		}
	}
	return env, nil
}

// Read only the top-level name; tug name needs no running engine or service configuration.
func composeName(files []string, env map[string]string) (string, error) {
	var name string
	for _, path := range files {
		data, err := os.ReadFile(path) //nolint:gosec // path selected by the user
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", path, err)
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var header struct {
				Name string `yaml:"name"`
			}
			err := decoder.Decode(&header)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", fmt.Errorf("reading name from %s: %w", path, err)
			}
			if header.Name != "" {
				name = header.Name
			}
		}
	}
	expanded, err := template.Substitute(name, func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	})
	if err != nil {
		return "", fmt.Errorf("interpolating Compose project name: %w", err)
	}
	return normalizeProjectName(expanded), nil
}

func worktreeProjectName(ctx context.Context, dir, base string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolving project directory: %w", err)
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolving project directory: %w", err)
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse",
		"--path-format=absolute", "--git-dir", "--git-common-dir", "--show-toplevel")
	cmd.Dir = abs
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("resolving Git project: %w", ctx.Err())
	}
	if err != nil {
		// Git is optional outside a worktree.
		if base == "" {
			base = normalizeProjectName(filepath.Base(abs))
		}
		return explicitName(base)
	}

	paths := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(paths) != 3 {
		return "", fmt.Errorf("unexpected git rev-parse output for %s", abs)
	}
	privateDir := filepath.Clean(strings.TrimSuffix(paths[0], "\r"))
	commonDir := filepath.Clean(strings.TrimSuffix(paths[1], "\r"))
	root := filepath.Clean(strings.TrimSuffix(paths[2], "\r"))
	repoName := filepath.Base(root)
	var suffix string
	if privateDir != commonDir {
		// The administrative directory survives branch changes and detached HEAD.
		sum := sha256.Sum256([]byte(filepath.Base(privateDir)))
		suffix = fmt.Sprintf("-%x", sum[:4])
		if base == "" {
			repoName, root, err = linkedWorktreeRoots(ctx, abs)
			if err != nil {
				return "", err
			}
		}
	}
	if base == "" {
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return "", fmt.Errorf("resolving directory within worktree: %w", err)
		}
		base = repoName
		if rel != "." {
			base += "-" + strings.ReplaceAll(filepath.ToSlash(rel), "/", "-")
		}
		base = normalizeProjectName(base)
	}
	return explicitName(base + suffix)
}

func linkedWorktreeRoots(ctx context.Context, dir string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "git", "worktree", "list", "--porcelain", "-z")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("listing git worktrees: %w", err)
	}
	// Git lists the main worktree first. Use the longest enclosing checkout
	// for linked trees nested in the main tree and for submodule worktrees.
	var primary, root string
	var bare bool
	for field := range strings.SplitSeq(string(out), "\x00") {
		if field == "bare" {
			bare = true
		}
		path, ok := strings.CutPrefix(field, "worktree ")
		if !ok {
			continue
		}
		path = filepath.Clean(path)
		if primary == "" {
			primary = path
		}
		rel, err := filepath.Rel(path, dir)
		if err == nil && filepath.IsLocal(rel) && len(path) > len(root) {
			root = path
		}
	}
	if root == "" {
		return "", "", fmt.Errorf("cannot identify linked worktree containing %s", dir)
	}
	repo := filepath.Base(primary)
	if bare {
		if repo == ".git" {
			repo = filepath.Base(filepath.Dir(primary))
		} else {
			repo = strings.TrimSuffix(repo, ".git")
		}
	}
	return repo, root, nil
}

func normalizeProjectName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, strings.ToLower(name))
	return strings.TrimLeft(name, "-_")
}
