package network

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"

	"github.com/spf13/cobra"
)

// NewExportCommand exports the network config JSON of an existing, fully
// converged installation. Read-only; refuses unless converged.
func NewExportCommand() *cobra.Command {
	var outputFile string
	cmd := &cobra.Command{
		Use:   "export <infra-id> [--output-file path]",
		Short: "Export the network config JSON of an existing, fully converged installation",
		Long: `Export the network config JSON for an existing, fully converged installation.

Read-only: every resource must already exist with the planned shape —
network, subnet in it with Private Google Access, router in the configured
region. The NAT is reported when present.

If anything is missing, the export fails with the findings and the command
to run first:

  osd network create <infra-id>

The JSON is exactly the --network-config-file input of 'osd cluster create'.`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			project, _ := cmd.Flags().GetString("project")
			region, _ := cmd.Flags().GetString("region")
			if project == "" {
				return fmt.Errorf("--project is required (or set OSD_PROJECT)")
			}
			if region == "" {
				return fmt.Errorf("--region is required (or set OSD_REGION)")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			infraID := args[0]
			project, _ := cmd.Flags().GetString("project")
			region, _ := cmd.Flags().GetString("region")
			output, _ := cmd.Flags().GetString("output-file")

			ctx := cmd.Context()
			client, err := networking.NewClient(ctx, project, region)
			if err != nil {
				return err
			}
			result, err := ExportNetworkConfig(ctx, client, project, region, infraID)
			if err != nil {
				return err
			}
			return writeOutput(result, output)
		},
	}
	cmd.Flags().StringVar(&outputFile, "output-file", "", "Path to write the JSON output to (default: stdout)")
	return cmd
}

// WriteConfig serializes the network config JSON exactly as the network
// create command emits it (2-space indent, trailing newline) and writes it to
// path (0600), or to stdout when path is empty. Shared by the CLI export and
// the TUI snapshot flow.
func WriteConfig(result *CreateOutput, path string) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to serialize result: %w", err)
	}
	data = append(data, '\n')
	if path != "" {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return fmt.Errorf("cannot write output file: %w", err)
		}
		return nil
	}
	_, err = os.Stdout.Write(data)
	return err
}

func writeOutput(result *CreateOutput, path string) error {
	return WriteConfig(result, path)
}
