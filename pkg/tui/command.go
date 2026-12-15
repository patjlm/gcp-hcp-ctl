package tui

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
)

// NewCommand returns the "tui" command. effective carries the resolved
// configuration (including the discovered platform API endpoint) prepared by
// the root command's PersistentPreRunE.
func NewCommand(effective *config.Config) *cobra.Command {
	var environment string
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Interactive terminal UI for clusters, nodepools, IAM and network infrastructure",
		Long: `Launch an interactive session (header, sidebar tree, detail panel) to browse
and manage everything the CLI manages: clusters and nodepools via the platform
API, Platform Roles and RoleBindings, the GCP IAM (WIF) and network
infrastructure of each installation (infra ID), and the installations
discoverable in the selected project.

Heavy flows (cluster/nodepool creation, IAM and network create/destroy,
preflight) run as child 'osd' processes with stdout/stderr streamed into a
blocking overlay (stdin closed). Simple reads, patches and deletes are
executed in-process against the same clients the CLI uses.

Keys: tab switches panes, arrows navigate, enter selects/expands, F refreshes
this view, R refreshes everything, r selects the region, ? help, q quits.
Destructive actions ask for typed confirmation.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
				return fmt.Errorf("tui requires an interactive terminal (stdin and stdout must be TTYs)")
			}
			if env, _ := cmd.Flags().GetString("environment"); strings.TrimSpace(env) != "" {
				effective.Environment = env
			}
			return run(cmd.Context(), effective, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&environment, "environment", "", "Environment for endpoint discovery (env: OSD_ENVIRONMENT); defaults to production when unset")
	return cmd
}
