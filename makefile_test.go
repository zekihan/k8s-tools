package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runMakeFixture(t *testing.T, target string, files map[string]string) (string, error) {
	t.Helper()
	makePath, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make is unavailable")
	}
	makefile, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files["Makefile"] = string(makefile)
	files["go.mod"] = "module fixture\n"
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, makePath, target)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "MAKEFLAGS=")
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("make %s timed out: %v\n%s", target, ctx.Err(), output)
	}
	return string(output), err
}

func TestMakeLintRejectsGofmtErrors(t *testing.T) {
	output, err := runMakeFixture(t, "lint", map[string]string{
		"VERSION":    "1.0.0\n",
		"main.go":    "package main\n\nfunc main() {}\n",
		"ignored.go": "//go:build ignore\n\npackage main\n\nfunc broken(\n",
	})
	if err == nil || !strings.Contains(output, "ignored.go:") {
		t.Fatalf("make lint = %v, want a gofmt failure for ignored.go\n%s", err, output)
	}
}

func TestMakeBuildRequiresVersion(t *testing.T) {
	for _, tc := range []struct{ name, version string }{
		{"missing", ""},
		{"empty", "\n"},
		{"whitespace", " \t\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				"main.go": "package main\nvar version = \"fixture\"\nfunc main() { println(version) }\n",
			}
			if tc.version != "" {
				files["VERSION"] = tc.version
			}
			output, err := runMakeFixture(t, "build", files)
			if err == nil || !strings.Contains(output, "VERSION is missing or empty") {
				t.Fatalf("make build = %v, want a version error\n%s", err, output)
			}
		})
	}
}
