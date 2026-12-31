package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func installHelm(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "helm"), []byte("#!/bin/sh\n"+script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Each fixture writes in its own chart directory, so concurrent Helm calls do
// not share an output file. No real Helm or cluster access is needed.
func helmFixture(t *testing.T, failed []bool) (string, []string) {
	t.Helper()
	installHelm(t, `[ "$*" = "dependency update" ] || exit 99
printf 'attempted\n' > .attempted
[ ! -f .fail ]
`)
	root := t.TempDir()
	var charts []string
	for i, fail := range failed {
		chart := filepath.Join(root, fmt.Sprintf("chart-%d", i))
		if err := os.Mkdir(chart, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte("apiVersion: v2\nname: fixture\nversion: 1.0.0\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if fail {
			if err := os.WriteFile(filepath.Join(chart, ".fail"), nil, 0644); err != nil {
				t.Fatal(err)
			}
		}
		charts = append(charts, chart)
	}
	return root, charts
}

func assertAttempted(t *testing.T, charts []string, want bool) {
	t.Helper()
	for _, chart := range charts {
		_, err := os.Stat(filepath.Join(chart, ".attempted"))
		if want && err != nil {
			t.Errorf("chart %s was not attempted: %v", chart, err)
		} else if !want && !os.IsNotExist(err) {
			t.Errorf("chart %s was attempted or stat failed: %v", chart, err)
		}
	}
}

func TestUpdateAll(t *testing.T) {
	for _, threads := range []int{1, 2} {
		for _, tc := range []struct {
			name   string
			failed []bool
		}{
			{"empty", nil},
			{"success", []bool{false, false, false}},
			{"mixed", []bool{true, false, true}},
			{"all-fail", []bool{true, true, true}},
		} {
			t.Run(fmt.Sprintf("%s/threads-%d", tc.name, threads), func(t *testing.T) {
				root, charts := helmFixture(t, tc.failed)
				err := updateAll(context.Background(), root, threads, defaultCommandTimeout)
				var wantErrors []string
				for i, fail := range tc.failed {
					if fail {
						wantErrors = append(wantErrors, "chart "+charts[i]+": error fetching: exit status 1")
					}
				}
				if len(wantErrors) == 0 {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					if err == nil || err.Error() != strings.Join(wantErrors, "\n") {
						t.Fatalf("error = %v, want %v", err, wantErrors)
					}
					var exitErr *exec.ExitError
					if !errors.As(err, &exitErr) {
						t.Fatal("aggregate does not preserve Helm exit error")
					}
				}
				assertAttempted(t, charts, true)
			})
		}
	}
}

func TestUpdateAllInvalidThreads(t *testing.T) {
	for _, threads := range []int{0, -1} {
		t.Run(fmt.Sprint(threads), func(t *testing.T) {
			root, charts := helmFixture(t, []bool{false})
			for _, dir := range []string{root, filepath.Join(root, "missing")} {
				err := updateAll(context.Background(), dir, threads, defaultCommandTimeout)
				if err == nil || !strings.Contains(err.Error(), "--threads must be greater than zero") {
					t.Fatalf("error = %v, want concurrency validation before discovery", err)
				}
			}
			assertAttempted(t, charts, false)
		})
	}
}

// Run the real CLI entry point in a child test process to observe os.Exit.
func TestUpdateCLIProcess(t *testing.T) {
	if os.Getenv("K8S_TOOLS_CLI_FIXTURE") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			main()
			os.Exit(0)
		}
	}
	t.Fatal("missing CLI argument separator")
}

func TestUpdateCLI(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failed  []bool
		threads string
		want    int
	}{
		{"success", []bool{false, false}, "2", 0},
		{"mixed", []bool{true, false, true}, "2", 1},
		{"all-fail", []bool{true, true}, "2", 1},
		{"empty", nil, "2", 0},
		{"zero", []bool{false}, "0", 1},
		{"negative", []bool{false}, "-1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, charts := helmFixture(t, tc.failed)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpdateCLIProcess$", "--", "--threads", tc.threads, "update", root)
			cmd.Env = append(os.Environ(), "K8S_TOOLS_CLI_FIXTURE=1")
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("CLI timed out: %v\n%s", ctx.Err(), output)
			}
			got := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatal(err)
				}
				got = exitErr.ExitCode()
			}
			if got != tc.want {
				t.Fatalf("exit = %d, want %d\n%s", got, tc.want, output)
			}
			valid := tc.threads == "2"
			assertAttempted(t, charts, valid)
			if !valid && !strings.Contains(string(output), "--threads must be greater than zero") {
				t.Fatalf("missing validation error: %s", output)
			}
			for i, fail := range tc.failed {
				if valid && fail && !strings.Contains(string(output), "chart "+charts[i]+": error fetching:") {
					t.Errorf("missing failed path %s in final error: %s", charts[i], output)
				}
			}
		})
	}
}

func TestUpdateCLIFailureDiagnosticsOnce(t *testing.T) {
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			root, charts := helmFixture(t, []bool{true, true, false})
			installHelm(t, `[ "$*" = "dependency update" ] || exit 99
printf 'attempted\n' > .attempted
case "${PWD##*/}" in
    chart-0)
        # The other worker can start chart-2 only after chart-1 has failed.
        while [ ! -f ../chart-2/.attempted ]; do sleep 0.01; done
        printf 'first repository rejected fixture\n' >&2
        exit 7
        ;;
    chart-1)
        printf 'second repository rejected fixture\n' >&2
        exit 8
        ;;
esac
`)
			code, output := runInputCLI(t, "--threads", "2", "--command-timeout", "5s", "--log-level", level, "update", root)
			if code != 1 {
				t.Fatalf("exit = %d, want 1\n%s", code, output)
			}
			assertAttempted(t, charts, true)
			previous := -1
			for i, diagnostic := range []string{"first repository rejected fixture", "second repository rejected fixture"} {
				if count := strings.Count(output, diagnostic); count != 1 {
					t.Errorf("diagnostic %q appears %d times, want 1\n%s", diagnostic, count, output)
				}
				detail := fmt.Sprintf("chart %s: error fetching: exit status %d; output: %s", charts[i], 7+i, diagnostic)
				if position := strings.Index(output, detail); position > previous {
					previous = position
				} else {
					t.Errorf("missing or out-of-order detail %q\n%s", detail, output)
				}
			}
		})
	}
}

func TestUpdateCLISuccessDiagnosticsRespectLogLevel(t *testing.T) {
	root, _ := helmFixture(t, []bool{false})
	installHelm(t, `[ "$*" = "dependency update" ] || exit 99
printf 'downloaded fixture dependency\n'
printf 'warning: fixture repository metadata is stale\n' >&2
`)
	for _, tc := range []struct {
		name  string
		flags []string
		want  int
	}{
		{"default", nil, 0},
		{"debug", []string{"--log-level", "debug"}, 1},
		{"verbose", []string{"--log-level", "error", "-v"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, output := runInputCLI(t, append(tc.flags, "update", root)...)
			if code != 0 {
				t.Fatalf("exit = %d, want 0\n%s", code, output)
			}
			for _, diagnostic := range []string{"downloaded fixture dependency", "warning: fixture repository metadata is stale"} {
				if count := strings.Count(output, diagnostic); count != tc.want {
					t.Errorf("diagnostic %q appears %d times, want %d\n%s", diagnostic, count, tc.want, output)
				}
			}
		})
	}
}

func TestUpdateCLIUsesRelativeHelmPaths(t *testing.T) {
	root, charts := helmFixture(t, []bool{false, false})
	installHelm(t, `[ "$*" = "dependency update" ] && [ -f Chart.yaml ] || exit 99
printf 'attempted\n' > .attempted
status=0
for path in "$HELM_REPOSITORY_CONFIG" "$HELM_REGISTRY_CONFIG" "$HELM_REPOSITORY_CACHE" "$HELM_KUBECAFILE" \
            "$HELM_CONTENT_CACHE" "$HELM_CONFIG_HOME" "$HELM_CACHE_HOME" "$HELM_DATA_HOME" "$HELM_PLUGINS"; do
    if [ ! -e "$path" ]; then
        printf 'missing Helm path: %s\n' "$path" >&2
        status=1
    fi
done
exit "$status"
`)
	t.Chdir(t.TempDir())
	for _, setting := range []struct {
		name, path, contents string
	}{
		{"HELM_REPOSITORY_CONFIG", "helm config/repositories.yaml", "apiVersion: v1\nrepositories: []\n"},
		{"HELM_REGISTRY_CONFIG", "helm config/registry.json", `{"auths":{}}`},
		{"HELM_KUBECAFILE", "helm config/ca.crt", "fixture\n"},
		{"HELM_REPOSITORY_CACHE", "repository-cache", ""},
		{"HELM_CONTENT_CACHE", "content-cache", ""},
		{"HELM_CONFIG_HOME", "config-home", ""},
		{"HELM_CACHE_HOME", "cache-home", ""},
		{"HELM_DATA_HOME", "data-home", ""},
		{"HELM_PLUGINS", "plugins", ""},
	} {
		if setting.contents == "" {
			if err := os.Mkdir(setting.path, 0755); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(setting.path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(setting.path, []byte(setting.contents), 0644); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv(setting.name, setting.path)
	}

	code, output := runInputCLI(t, "--threads", "2", "update", root)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 with caller-relative Helm paths\n%s", code, output)
	}
	assertAttempted(t, charts, true)
}

func TestUpdateCLIResolvesKubeconfigList(t *testing.T) {
	root, charts := helmFixture(t, []bool{false})
	installHelm(t, `printf 'attempted\n' > .attempted
[ "$KUBECONFIG" = "$EXPECTED_KUBECONFIG" ] || exit 1
`)
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(root, "absolute.config")
	sep := string(os.PathListSeparator)
	t.Setenv("KUBECONFIG", strings.Join([]string{absolute, "first config", "", "second.config"}, sep))
	t.Setenv("EXPECTED_KUBECONFIG", strings.Join([]string{absolute, filepath.Join(cwd, "first config"), "", filepath.Join(cwd, "second.config")}, sep))

	code, output := runInputCLI(t, "update", root)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 with caller-relative KUBECONFIG entries\n%s", code, output)
	}
	assertAttempted(t, charts, true)
}
