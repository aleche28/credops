// Package cli builds the credops command tree and runs it.
package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/aleche28/credops/internal/config"
	"github.com/aleche28/credops/internal/version"
)

// configFlag names the configuration file (ADR-0005). It is persistent so that every command
// accepts it, but only a command that reads the file checks that it exists.
const configFlag = "config"

func newRootCmd() *cobra.Command {
	// No Run: a bare `credops` prints help, and an unknown subcommand is an error.
	root := &cobra.Command{
		Use:           "credops",
		Short:         "monitor expiring credentials",
		Long:          `Monitor expiring Entra ID app registration secrets and certificates across multiple tenants.`,
		SilenceErrors: true,
		SilenceUsage:  true,
		Version:       version.Get().String(),
	}

	// not shorthand 'v' cause maybe I will use that for 'verbose'
	root.Flags().Bool("version", false, "Print current version")
	root.PersistentFlags().String(configFlag, "",
		"configuration file (default: config.yaml in the credops user config directory; env "+config.EnvVar+")")
	root.AddCommand(newVersionCmd())
	root.SetVersionTemplate("{{.Version}}\n")
	return root
}

// configPath returns the --config value for config.Read: "" when the flag wasn't given. The
// flag is persistent, so it is visible from any command.
func configPath(cmd *cobra.Command) (string, error) {
	f := cmd.Flags().Lookup(configFlag)
	if f.Changed && f.Value.String() == "" {
		return "", errors.New("--config: empty path")
	}
	return f.Value.String(), nil
}
