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

// KubeContext returns the kubeconfig context of the e2e kind cluster: kind-$KIND_CLUSTER.
func KubeContext() string {
	return "kind-" + Env("KIND_CLUSTER", "cost-collector-e2e")
}

// Kubectl runs kubectl with the given arguments against the e2e kind cluster context.
func Kubectl(args ...string) (string, error) {
	return Run("kubectl", append([]string{"--context", KubeContext()}, args...)...)
}

// KubectlInput runs kubectl with input on stdin against the e2e kind cluster context.
func KubectlInput(input string, args ...string) (string, error) {
	return RunInput(input, "kubectl", append([]string{"--context", KubeContext()}, args...)...)
}

// Helm runs helm with the given arguments against the e2e kind cluster context.
func Helm(args ...string) (string, error) {
	return Run("helm", append([]string{"--kube-context", KubeContext()}, args...)...)
}

// KubectlApply creates or updates an object. It renders the object with
// `kubectl <create args> --dry-run=client -o yaml` and applies it, so it works when the object exists.
func KubectlApply(createArgs ...string) error {
	manifest, err := Kubectl(append(createArgs, "--dry-run=client", "-o", "yaml")...)
	if err != nil {
		return err
	}
	_, err = KubectlInput(manifest, "apply", "-f", "-")
	return err
}

// Env returns the value of an environment variable, or def when it is unset.
func Env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}
