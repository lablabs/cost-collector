package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// execute runs the root command with args and returns its output and error.
func execute(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func TestHelpListsAgentAndControllerRuntimeFlags(t *testing.T) {
	out, err := execute(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--leader-elect", "--health-probe-bind-address", "--zap-devel", "--zap-log-level", "--kubeconfig", "COST_AGENT_"} {
		if !strings.Contains(out, flag) {
			t.Errorf("help does not contain %s:\n%s", flag, out)
		}
	}
}

func TestZapBoolFlagParses(t *testing.T) {
	// An empty probe address fails validation, so the agent does not start.
	// A parse error of --zap-devel would come first, with a different message.
	_, err := execute(t, "--zap-devel", "--zap-log-level=debug", "--health-probe-bind-address=")
	if err == nil || !strings.Contains(err.Error(), "--health-probe-bind-address") {
		t.Fatalf("error = %v, want validation error only", err)
	}
}

func TestEnvSetsFlag(t *testing.T) {
	t.Setenv("COST_AGENT_HEALTH_PROBE_BIND_ADDRESS", "")
	t.Setenv("COST_AGENT_ZAP_LOG_LEVEL", "loud")
	_, err := execute(t)
	if err == nil || !strings.Contains(err.Error(), "COST_AGENT_ZAP_LOG_LEVEL") {
		t.Fatalf("error = %v, want env parse error", err)
	}
}

func TestValidateJoinsErrors(t *testing.T) {
	o := NewOptions()
	o.ProbeAddr = ""
	o.LeaderElectionID = ""
	err := o.Validate()
	if err == nil || !strings.Contains(err.Error(), "--health-probe-bind-address") || !strings.Contains(err.Error(), "--leader-election-id") {
		t.Fatalf("Validate() = %v, want both errors", err)
	}
}

func TestManagerOptions(t *testing.T) {
	o := NewOptions()
	o.LeaderElectionNS = "cost"
	m := o.ManagerOptions()
	if !m.LeaderElection || m.LeaderElectionNamespace != "cost" || m.LeaderElectionID != "cost-agent.lablabs.io" || m.Scheme == nil {
		t.Fatalf("ManagerOptions() = %+v", m)
	}
}

func TestVersionSubcommand(t *testing.T) {
	out, err := execute(t, "version")
	if err != nil || !strings.Contains(out, "commit") {
		t.Fatalf("version output = %q, err = %v", out, err)
	}
}

func TestManagerOptionsUsesCacheTransforms(t *testing.T) {
	if n := len(NewOptions().ManagerOptions().Cache.ByObject); n != 2 {
		t.Fatalf("Cache.ByObject has %d entries, want 2", n)
	}
}
