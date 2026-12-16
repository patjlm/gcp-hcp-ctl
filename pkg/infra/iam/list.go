package iam

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/auth"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	gcpiam "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/iam"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/installations"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
)

// NewListCommand lists the installations (infra IDs) discoverable in the
// configured project, read-only. Sources: platform API clusters and GCP IAM
// (component SAs, WIF pools, custom roles). Network artifacts are not
// probed; see 'osd network list' for the network side.
func NewListCommand(effective *config.Config) *cobra.Command {
	var outputFmt string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installations (infra IDs) in the project",
		Long: `List the installations discoverable in the project. Read-only.

Sources: platform API clusters and GCP IAM (component service accounts,
WIF pools, project custom roles). Network artifacts are not probed; see
osd network list for the network side.

Output formats: text prints the per-install summary table; json and yaml
print one list of infra IDs, each with its sources and the raw resources
discovered for it (kind, region, name, raw API object).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, _ := cmd.Flags().GetString("project")
			if strings.TrimSpace(project) == "" {
				return fmt.Errorf("project is required (set --project, OSD_PROJECT, or project in config)")
			}

			ctx := cmd.Context()
			iamProbe := func() (installations.Client, error) { return gcpiam.NewClient(ctx, project) }

			// Best effort: without platform API access, list the GCP-stamped
			// resources only.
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

			discoveryInput := installations.NewProbeInput(iamProbe, nil, clusters)
			result := installations.DiscoverIAM(ctx, discoveryInput)
			for _, problem := range result.Problems {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", problem)
			}
			if format := output.ParseFormat(outputFmt); format != output.FormatText {
				// JSON/YAML print the discovered installations, each with the
				// resources found for it, not the table's one-line summary.
				return installations.PrintInstallations(cmd.OutOrStdout(), format, result.Installations)
			}
			if len(result.Installations) == 0 {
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
