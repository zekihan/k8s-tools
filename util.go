package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// isHelmDir checks if a directory contains a Helm Chart.yaml file.
func isHelmDir(dir string) (bool, error) {
	chartPath := filepath.Join(dir, "Chart.yaml")
	info, err := os.Stat(chartPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("error checking Helm chart %s: %w", chartPath, err)
	}
	return info.Mode().IsRegular(), nil
}

const defaultCommandTimeout = 5 * time.Minute
const maxCommandOutput = 64 * 1024

// tailBuffer retains bounded diagnostics while continuing to drain both streams.
// os/exec serializes writes when stdout and stderr use the same writer.
type tailBuffer struct {
	data      []byte
	start     int
	truncated bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= maxCommandOutput {
		b.truncated = len(b.data) > 0 || n > maxCommandOutput
		b.data = append(b.data[:0], p[n-maxCommandOutput:]...)
		b.start = 0
		return n, nil
	}
	if fill := min(n, maxCommandOutput-len(b.data)); fill > 0 {
		b.data = append(b.data, p[:fill]...)
		p = p[fill:]
	}
	if len(p) > 0 {
		// Once full, the buffer is a ring with the oldest byte at start.
		b.truncated = true
		written := copy(b.data[b.start:], p)
		copy(b.data, p[written:])
		b.start = (b.start + len(p)) % maxCommandOutput
	}
	return n, nil
}

func (b *tailBuffer) String() string {
	if b.start == 0 {
		return string(b.data)
	}
	return string(b.data[b.start:]) + string(b.data[:b.start])
}

func setHelmPathOverrides(cmd *exec.Cmd) error {
	var prefix string
	for _, name := range []string{
		"HELM_CACHE_HOME",
		"HELM_CONFIG_HOME",
		"HELM_CONTENT_CACHE",
		"HELM_DATA_HOME",
		"HELM_KUBECAFILE",
		"HELM_PLUGINS",
		"HELM_REGISTRY_CONFIG",
		"HELM_REPOSITORY_CACHE",
		"HELM_REPOSITORY_CONFIG",
		"KUBECONFIG",
	} {
		value := os.Getenv(name)
		paths := []string{value}
		if name == "KUBECONFIG" {
			paths = filepath.SplitList(value)
		}
		changed := false
		for i, path := range paths {
			if path == "" || filepath.IsAbs(path) {
				continue
			}
			if prefix == "" {
				cwd, err := os.Getwd()
				if err != nil {
					return fmt.Errorf("resolve relative Helm paths: %w", err)
				}
				sep := string(filepath.Separator)
				prefix = strings.TrimSuffix(cwd, sep) + sep
				cmd.Env = cmd.Environ()
			}
			// Keep components that Helm may resolve through symlinks.
			paths[i] = prefix + path
			changed = true
		}
		if changed {
			cmd.Env = append(cmd.Env, name+"="+strings.Join(paths, string(os.PathListSeparator)))
		}
	}
	return nil
}

func runCommand(ctx context.Context, timeout time.Duration, dir, name string, arg ...string) (string, error) {
	if timeout <= 0 {
		return "", fmt.Errorf("--command-timeout must be greater than zero (got %s)", timeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, arg...)
	cmd.Dir = dir
	if name == "helm" {
		if err := setHelmPathOverrides(cmd); err != nil {
			return "", err
		}
	}
	// Bound waits for output pipes even if a descendant escapes the process group.
	cmd.WaitDelay = time.Second
	cleanup := configureCommand(cmd)
	var output tailBuffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	// CommandContext stops watching when the process exits, but a helper
	// can still hold an output pipe open past the deadline.
	err = errors.Join(err, ctx.Err())
	if err != nil {
		cleanup()
	}
	result := strings.TrimSpace(output.String())
	if output.truncated {
		result = "[output truncated; last 64 KiB]\n" + result
	}
	return result, err
}

// findHelmCharts recursively walks through directories to find Helm charts.
func findHelmCharts(ctx context.Context, searchDir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(searchDir)
	if err != nil {
		return nil, fmt.Errorf("error reading directory %s: %w", searchDir, err)
	}

	// A chart owns its vendored subcharts. Apply the same stop-at-chart rule
	// whether searchDir was reached recursively or supplied by the caller.
	isChart, err := isHelmDir(searchDir)
	if err != nil {
		return nil, err
	}
	if isChart {
		return []string{searchDir}, nil
	}

	charts := make([]string, 0)

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() {
			continue
		}

		fullPath := filepath.Join(searchDir, entry.Name())
		isChart, err := isHelmDir(fullPath)
		if err != nil {
			return nil, err
		}
		if isChart {
			charts = append(charts, fullPath)
			continue
		}

		subCharts, err := findHelmCharts(ctx, fullPath)
		if err != nil {
			return nil, err
		}
		charts = append(charts, subCharts...)
	}

	return charts, nil
}
