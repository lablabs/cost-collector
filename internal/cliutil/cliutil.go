// Package cliutil holds the CLI helpers that cost-agent and cost-collector share.
//
// Both apps use cobra and pflag. Each flag can also come from an environment
// variable PREFIX_FLAG_NAME. The precedence is: flag > env > default.
package cliutil

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/version"
)

// BindEnv sets each flag that the command line did not set from the variable PREFIX_FLAG_NAME.
func BindEnv(fs *pflag.FlagSet, prefix string) error {
	var errs []error
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			return
		}
		name := EnvName(prefix, f.Name)
		if v, ok := os.LookupEnv(name); ok {
			if err := fs.Set(f.Name, v); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
	})
	return errors.Join(errs...)
}

// EnvName returns the environment variable name of a flag, for example COST_AGENT_LEADER_ELECT.
func EnvName(prefix, flag string) string {
	return prefix + "_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

// EnvUsage returns the help text that explains the environment variables of an app.
// exampleFlag is a flag of the app, used in the example.
func EnvUsage(prefix, exampleFlag string) string {
	return fmt.Sprintf("Each flag can also come from the environment variable %s_<FLAG_NAME>,\n"+
		"for example --%s from %s. A flag on the command line wins.", prefix, exampleFlag, EnvName(prefix, exampleFlag))
}

// NewRoot returns a root command with the settings that both apps share: no usage
// dump on errors (main prints the error once), no completion command, and
// environment variables bound before each command runs.
func NewRoot(use, short, long, envPrefix string) *cobra.Command {
	return &cobra.Command{
		Use:               use,
		Short:             short,
		Long:              long,
		SilenceUsage:      true,
		SilenceErrors:     true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return BindEnv(cmd.Flags(), envPrefix)
		},
	}
}

// NewVersionCommand returns the "version" subcommand that prints the build version.
func NewVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			return err
		},
	}
}
