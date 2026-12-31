# k8s-tools

Update Helm chart dependencies in a directory and its child directories.

```sh
k8s-tools update ./charts
k8s-tools -threads 4 --command-timeout 2m update ./charts
k8s-tools --version
```

The update command runs `helm dependency update` for each discovered chart. Helm must be available on PATH. Without a directory argument, the command searches `$HOME/repos`. If `HOME` is unset or empty, specify a directory.

An explicit directory argument must be nonempty and is used literally. Use `.` for the current directory. The shell handles any desired variable expansion. Only one directory argument is accepted. Global flags must precede `update`. Extra arguments, including flags after the directory, fail before discovery or Helm execution.

Relative Helm path overrides such as `HELM_REPOSITORY_CONFIG=./repositories.yaml`, `HELM_REGISTRY_CONFIG=./registry.json`, and `HELM_KUBECAFILE=./ca.crt` resolve from the directory where you run `k8s-tools`. The same applies to each relative entry in `KUBECONFIG`. Helm runs each update in the corresponding chart directory.

Individual chart failures are logged, and independent charts continue processing. The command exits with status 0 only when every discovered chart succeeds (including when no charts are found). It exits with status 1 if any chart fails or chart discovery fails; the final error lists every failed chart path. `--threads` defaults to the number of CPUs available to the process, must be greater than zero, and must precede `update`; invalid concurrency exits with status 1 before chart discovery or Helm execution.

Each Helm invocation has a five-minute deadline, configurable with the global `--command-timeout` duration flag (for example `30s` or `2m`). The value must be positive and the flag must precede `update`. A timeout fails that chart and lets independent charts continue. SIGINT (Ctrl-C) or SIGTERM cancels discovery and scheduling, stops running Helm process groups on Linux/macOS, waits for workers, and exits with status 1. Previously recorded failures remain in the final error. Descendants that deliberately create a new process group/session are outside group cleanup; output-pipe waits are bounded to one additional second. Discovery checks cancellation between filesystem operations; an individual blocked filesystem call cannot be interrupted.

When a log write hits a closed pipe, the CLI stops active Helm process groups before exiting with SIGPIPE.

Helm diagnostics retain the last 64 KiB of combined stdout/stderr per command and mark truncated output. The final error includes each failed chart's diagnostics once, in discovery order. Use `-v` or `--log-level debug` to show output from successful Helm commands. The default log level is `info`; `--log-level` also accepts `warn` and `error`. `-v` takes precedence over `--log-level`.

Discovery updates root charts only: once a chart is found, its directory is not traversed, so vendored subcharts remain owned by their parent chart. Discovery does not follow symlinked directories encountered during the walk.

Discovery treats a missing `Chart.yaml` as a non-chart. Other filesystem errors (such as a symlink loop or inaccessible chart path) abort discovery with the affected path and exit status 1 before any Helm updates start. A directory named `Chart.yaml` is not a chart file.

## Build and verify

Use the Go version in `go.mod`. Run `make check` for formatting, vet, race tests, and a local binary. Run `make release-check` with the GoReleaser version pinned in `.github/workflows/checks.yaml` to create Linux and macOS archives for amd64 and arm64 plus SHA-256 checksums without publishing.

`VERSION` records the application version. Keep it aligned with the default version in `main.go` and the release snapshot version. Release tags use `v<VERSION>`.

## Release

The release workflow checks a version tag before publishing CLI archives and checksums to GitHub. Pull request checks use read-only repository access and no secrets. Only the tag-triggered publication job receives contents:write, using the job's short-lived `GITHUB_TOKEN`. No repository secrets are required.

Publishing and manual recovery: [Publishing](docs/publishing.md).
