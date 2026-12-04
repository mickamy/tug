package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mickamy/tug/internal/compose"
	"github.com/mickamy/tug/internal/config"
	"github.com/mickamy/tug/internal/override"
)

func writeFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkName(t *testing.T, want string, args ...string) {
	t.Helper()
	flags, _, _, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	e, err := configure(t.Context(), flags, false)
	if err != nil {
		t.Fatal(err)
	}
	if e.name != want {
		t.Fatalf("%v: got %q, want %q", args, e.name, want)
	}
}

func TestProjectNameOutsideGit(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "unrelated")
	dir := filepath.Join(t.TempDir(), "My.App")
	writeFixture(t, filepath.Join(dir, "compose.yml"), "services: {}")
	t.Chdir(dir)
	t.Setenv("PATH", t.TempDir()) // name needs neither Git nor Docker
	checkName(t, "myapp")
	checkName(t, "myapp", "--env-file", "unused.env")
	writeFixture(t, "other_project/compose.yaml", "services: {}")
	checkName(t, "other_project", "--project-directory", "other_project")

	var flags globalFlags
	e, err := configure(t.Context(), flags, false)
	if err != nil {
		t.Fatal(err)
	}
	proj := compose.Project{
		Name: e.name, Services: []compose.Service{
			{Name: "api", Image: "node:20", Ports: []compose.Port{{Host: 3000, Container: 3000}}},
		},
	}
	var cfg config.Config
	classified, err := override.Classify(proj, cfg)
	if err != nil {
		t.Fatal(err)
	}
	data, err := override.Generate(proj, classified)
	if err != nil || !strings.Contains(string(data), "api.myapp.localhost") {
		t.Fatalf("route: %s, %v", data, err)
	}
}

func TestWorktreeNamesAndPrecedence(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	if err := os.Unsetenv("COMPOSE_PROJECT_NAME"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COMPOSE_DISABLE_ENV_FILE", "false")
	t.Setenv("COMPOSE_ENV_FILES", "")
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "shop")
	linked := filepath.Join(tmp, "generated-checkout")
	for _, folder := range []string{"", "mcp", "apps/web"} {
		writeFixture(t, filepath.Join(mainDir, folder, "compose.yml"), "services: {}")
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test fixture commands
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, output, err)
		}
	}
	git(mainDir, "init", "-q")
	git(mainDir, "add", ".")
	git(mainDir, "-c", "user.name=Tug", "-c", "user.email=test@example.org",
		"-c", "commit.gpgSign=false", "commit", "-qm", "fixture")
	git(mainDir, "worktree", "add", "--detach", linked, "HEAD")

	sum := sha256.Sum256([]byte(filepath.Base(linked)))
	suffix := fmt.Sprintf("-%x", sum[:4])
	for _, tree := range []struct{ dir, id string }{{mainDir, ""}, {linked, suffix}} {
		t.Chdir(tree.dir)
		checkName(t, "shop"+tree.id)
		checkName(t, "shop-mcp"+tree.id, "-f", "mcp/compose.yml")
		checkName(t, "shop-apps-web"+tree.id, "--project-directory", "apps/web")
		writeFixture(t, "override.yml", "name: storefront\nservices: {}")
		checkName(t, "storefront"+tree.id, "-f", "mcp/compose.yml", "--override", "override.yml")
	}
	git(linked, "checkout", "-qb", "renamed-branch")
	checkName(t, "shop"+suffix)
	writeFixture(t, "mcp/.env", "TUG_TEST_PREFIX=from-dotenv\nCOMPOSE_PROJECT_NAME=ignored\n")
	checkName(t, "shop-mcp"+suffix, "-f", "mcp/compose.yml")
	checkName(t, "storefront"+suffix, "-f", "mcp/compose.yml", "--override", "override.yml")
	writeFixture(t, "one.env", "TUG_TEST_PREFIX=first\nCOMPOSE_PROJECT_NAME=ignored\n")
	writeFixture(t, "two.env", "TUG_TEST_PREFIX=last\nCOMPOSE_PROJECT_NAME=also-ignored\n")
	writeFixture(t, "named.yml", "name: ${TUG_TEST_PREFIX:-fallback}-app\nservices: {}")
	checkName(t, "fallback-app"+suffix, "--override", "named.yml")
	checkName(t, "from-dotenv-app"+suffix, "-f", "mcp/compose.yml", "--override", "named.yml")
	checkName(t, "last-app"+suffix, "--env-file", "one.env", "--env-file=two.env", "--override", "named.yml")
	t.Setenv("COMPOSE_PROJECT_NAME", "shell-name")
	checkName(t, "shop"+suffix)
	checkName(t, "storefront"+suffix, "--env-file", "two.env", "--override", "override.yml")
	checkName(t, "cli", "-pold", "--project-name=cli", "--env-file", "two.env")
}

func TestRememberedComposeInputs(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFixture(t, "base.yml", "services: {}")
	writeFixture(t, "dev.yml", "name: custom\nservices: {}")
	writeFixture(t, overridePath, "x-tug-files: [base.yml, dev.yml]\nx-tug-project: custom\nservices: {}")
	var flags globalFlags
	e, err := configure(t.Context(), flags, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "custom", "-f", "base.yml", "-f", "dev.yml", "-f", overridePath}
	if got := e.composeArgs(e.active); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	writeFixture(t, "dev.yml", "name: other\nservices: {}")
	e, err = configure(t.Context(), flags, true)
	if err != nil || e.active {
		t.Fatalf("another project's override should be inactive: %v, %v", e.active, err)
	}
}
