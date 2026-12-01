package cliutil

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newFlagSet() (*pflag.FlagSet, *string, *[]string) {
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	addr := fs.String("listen-address", ":8080", "")
	origins := fs.StringSlice("allowed-origins", nil, "")
	return fs, addr, origins
}

func TestEnvName(t *testing.T) {
	if got := EnvName("COST_AGENT", "leader-election-namespace"); got != "COST_AGENT_LEADER_ELECTION_NAMESPACE" {
		t.Fatalf("EnvName() = %q", got)
	}
}

func TestBindEnvSetsUnchangedFlags(t *testing.T) {
	t.Setenv("APP_LISTEN_ADDRESS", ":9090")
	t.Setenv("APP_ALLOWED_ORIGINS", "a.example,b.example")
	fs, addr, origins := newFlagSet()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}

	if err := BindEnv(fs, "APP"); err != nil {
		t.Fatalf("BindEnv() error = %v", err)
	}
	if *addr != ":9090" || len(*origins) != 2 {
		t.Fatalf("addr = %q, origins = %v", *addr, *origins)
	}
}

func TestBindEnvFlagWinsOverEnv(t *testing.T) {
	t.Setenv("APP_LISTEN_ADDRESS", ":9090")
	fs, addr, _ := newFlagSet()
	if err := fs.Parse([]string{"--listen-address", ":7070"}); err != nil {
		t.Fatal(err)
	}

	if err := BindEnv(fs, "APP"); err != nil {
		t.Fatalf("BindEnv() error = %v", err)
	}
	if *addr != ":7070" {
		t.Fatalf("addr = %q, want the flag value", *addr)
	}
}

func TestBindEnvReportsInvalidValue(t *testing.T) {
	t.Setenv("APP_TIMEOUT", "soon")
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.Duration("timeout", 0, "")

	err := BindEnv(fs, "APP")
	if err == nil || !strings.Contains(err.Error(), "APP_TIMEOUT") {
		t.Fatalf("BindEnv() error = %v, want error that names APP_TIMEOUT", err)
	}
}

func TestVersionCommandPrintsVersion(t *testing.T) {
	cmd := NewVersionCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "commit") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestNewRootBindsEnvAndHidesCompletion(t *testing.T) {
	t.Setenv("APP_NAME", "from-env")
	var got string
	root := NewRoot("app", "short", "long", "APP")
	root.Flags().StringVar(&got, "name", "default", "")
	root.RunE = func(*cobra.Command, []string) error { return nil }
	root.SetArgs(nil)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if got != "from-env" {
		t.Fatalf("name = %q, want from-env", got)
	}
	for _, c := range root.Commands() {
		if c.Name() == "completion" {
			t.Fatal("completion command is enabled")
		}
	}
}
