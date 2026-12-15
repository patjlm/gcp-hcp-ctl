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
	gcpnetwork "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/installations"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
)

// NewListCommand lists the installations (infra IDs) discoverable in the
// configured project, read-only. Sources: platform API clusters, GCP IAM
// (component SAs, WIF pools, custom roles) and, with a region, GCE network
// resources (networks, subnets, routers).
func NewListCommand(effective *config.Config) *cobra.Command {
	var outputFmt string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installations (infra IDs) in the project",
		Long: `List the installations discoverable in the project. Read-only.

Sources: platform API clusters, GCP IAM (component service accounts, WIF
pools, project custom roles) and, when --region is set, GCE network
resources (networks globally; subnets and routers in the region).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			project, _ := cmd.Flags().GetString("project")
			region, _ := cmd.Flags().GetString("region")
			if strings.TrimSpace(project) == "" {
				return fmt.Errorf("project is required (set --project, OSD_PROJECT, or project in config)")
			}

			ctx := cmd.Context()
			iamClient, iamErr := gcpiam.NewClient(ctx, project)
			if iamErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: IAM discovery unavailable: %v\n", iamErr)
			}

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

			var netClient *gcpnetwork.Client
			var netErr error
			if strings.TrimSpace(region) != "" {
				if client, err := gcpnetwork.NewClient(ctx, project, region); err == nil {
					netClient = client
				} else {
					netErr = err
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: network discovery unavailable: %v\n", err)
				}
			} else {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: network discovery skipped: --region not set")
			}

			result := installations.Discover(ctx, installations.Input{
				IAM:        iamClient,
				IAMErr:     iamErr,
				Network:    netClient,
				NetworkErr: netErr,
				Region:     region,
				Clusters:   clusters,
			})
			for _, problem := range result.Problems {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", problem)
			}
			if output.ParseFormat(outputFmt) != output.FormatText {
				return output.PrintJSON(cmd.OutOrStdout(), result.Installations)
			}
			if len(result.Installations) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No installations discovered in this project.")
				return nil
			}
			table := output.NewTable(cmd.OutOrStdout(), "INFRA ID", "SOURCES")
			sort.Slice(result.Installations, func(i, j int) bool { return result.Installations[i].ID < result.Installations[j].ID })
			for _, inst := range result.Installations {
				table.AddRow(inst.ID, strings.Join(inst.Sources, ", "))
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
