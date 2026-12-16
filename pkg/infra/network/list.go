// Package network provides the parent `network` command with the create,
// export, and destroy subcommands. NewListCommand lists the network-side
// half of installation discovery: the platform API clusters and every
// GCP network artifact carrying the installation naming scheme or stamp
// (networks, regional subnets, routers). IAM artifacts are not probed; see
// `osd iam list` for the IAM side. Read-only.
package network

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/auth"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/installations"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
)

// NewListCommand lists the installations (infra IDs) discoverable in the
// configured project from the network side, read-only. All probing is
// regionless: networks globally, and subnets/routers across every region via
// aggregated lists. The region is read from the artifacts that carry it.
// IAM artifacts are not probed; see `osd iam list` for the IAM side.
func NewListCommand(effective *config.Config) *cobra.Command {
	var outputFmt string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List network installations (infra IDs) discoverable in the project",
		Long: `List the installations discoverable in the project that have network-side resources, read-only.

Sources: platform API clusters, GCP network resources (networks globally;
subnets and routers across every region). The region is read from the
artifacts that carry it; the REGION column is empty when no regional
artifact was found. IAM artifacts are not probed; see osd iam list for
the IAM side.

Output formats: text prints the per-install summary table; json and yaml
print one list of infra IDs, each with its sources and the raw resources
discovered for it (kind, region, name, raw API object).`,
		Args: cobra.NoArgs,
		// No --region validation here; networks are global and subnets/routers
		// degrade to a warning when region is unset. Run the root hook only.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if root := cmd.Root(); root != nil && root.PersistentPreRunE != nil {
				return root.PersistentPreRunE(cmd, args)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, _ := cmd.Flags().GetString("project")
			if strings.TrimSpace(project) == "" {
				return fmt.Errorf("project is required (set --project, OSD_PROJECT, or project in config)")
			}

			ctx := cmd.Context()
			region := effective.Region
			// Network discovery is regionless (aggregated lists); --region
			// filters the result to that region (plus unattributed installs)
			// and anchors the platform API endpoint resolution below.
			netProbe := func() (installations.NetworkClient, error) {
				return networking.NewProjectClient(ctx, project)
			}

			// Best effort: without platform API access, list the network
			// artifacts only.
			var clusters []*gcpv1.Cluster
			if info, err := discovery.NewResolver().Region(ctx, effective); err == nil && info.PlatformAPIEndpoint != "" {
				if platformClient, clientErr := platformapi.NewClient(info.PlatformAPIEndpoint, project, auth.NewTokenSource(auth.PlatformAPIAudience)); clientErr == nil {
					if clusterList, listErr := platformClient.Clusters().List(ctx, project); listErr == nil {
						clusters = clusterPtrs(clusterList.Items)
					} else {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: listing clusters: %v\n", listErr)
					}
				} else {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: platform API client: %v\n", clientErr)
				}
			}

			discoveryInput := installations.NewProbeInput(nil, netProbe, clusters)
			result := installations.DiscoverNetwork(ctx, discoveryInput)
			var hidden int
			result, hidden = installations.FilterByRegion(result, region)
			if hidden > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: hiding %d installation(s) attributed to other regions (unset --region to see all)\n", hidden)
			}
			for _, problem := range result.Problems {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", problem)
			}
			if format := output.ParseFormat(outputFmt); format != output.FormatText {
				// JSON/YAML print the discovered installations, each with the
				// resources found for it, not the table's one-line summary.
				return installations.PrintInstallations(cmd.OutOrStdout(), format, result.Installations)
			}
			if len(result.Installations) == 0 {
				if hidden > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "No installations attributed to region %q; %d in other region(s) hidden (unset --region to see all).\n", region, hidden)
					return nil
				}
				fmt.Fprintln(cmd.OutOrStdout(), "No installations discovered in this project.")
				return nil
			}
			table := output.NewTable(cmd.OutOrStdout(), "INFRA ID", "REGION", "SOURCES")
			sort.Slice(result.Installations, func(i, j int) bool { return result.Installations[i].ID < result.Installations[j].ID })
			for _, inst := range result.Installations {
				table.AddRow(inst.ID, inst.Region, strings.Join(inst.Sources, ", "))
			}
			return table.Flush()
		},
	}
	cmd.Flags().StringVarP(&outputFmt, "output", "o", "text", "Output format: text, json, yaml")
	return cmd
}

func clusterPtrs(in []gcpv1.Cluster) []*gcpv1.Cluster {
	out := make([]*gcpv1.Cluster, len(in))
	for i := range in {
		out[i] = &in[i]
	}
	return out
}
