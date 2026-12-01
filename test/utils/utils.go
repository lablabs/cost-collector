// Package utils holds helpers for the e2e tests.
package utils

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2" //nolint:staticcheck // ginkgo DSL
)

// ProjectDir returns the repository root.
func ProjectDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// Run executes a command in the repository root and returns its combined output.
func Run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...) //nolint:gosec // test helper runs fixed tools
	cmd.Dir = ProjectDir()
	cmd.Env = os.Environ()
	command := strings.Join(cmd.Args, " ")
	_, _ = fmt.Fprintf(GinkgoWriter, "running: %s\n", command)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s failed: %w: %s", command, err, out)
	}
	return string(out), nil
}

// RunInput executes a command in the repository root with input on stdin and returns its combined output.
func RunInput(input, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...) //nolint:gosec // test helper runs fixed tools
	cmd.Dir = ProjectDir()
	cmd.Env = os.Environ()
	cmd.Stdin = strings.NewReader(input)
	command := strings.Join(cmd.Args, " ")
	_, _ = fmt.Fprintf(GinkgoWriter, "running: %s (with stdin)\n", command)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s failed: %w: %s", command, err, out)
	}
	return string(out), nil
}

// Kubectl runs kubectl with the given arguments.
func Kubectl(args ...string) (string, error) {
	return Run("kubectl", args...)
}

// Env returns the value of an environment variable, or def when it is unset.
func Env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}
