package cli

import (
	"fmt"
	"strings"

	"github.com/openshift-online/gcp-hcp-ctl/internal/exit"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/preflight"

	"github.com/spf13/cobra"
)

// Aliases kept for the existing white-box tests; the engine lives in pkg/preflight.
type preflightOptions = preflight.Options
type preflightClients = preflight.Clients
type preflightClientsKey = preflight.ClientsKey
type preflightReport = preflight.Report
type preflightCheck = preflight.Check
type preflightQuotaReport = preflight.QuotaReport
type quotaFinding = preflight.QuotaFinding

func newPreflightCmd(effective *config.Config) *cobra.Command {
	opts := &preflight.Options{}
	cmd := &cobra.Command{
		Use:   "preflight",
		Short: "Check a project and existing infrastructure before cluster creation",
		Long: `Check project status, billing and required Google Cloud APIs without
creating or modifying resources. Google Cloud read credentials are required.

To check existing IAM and network resources, also pass --iam-config-file and
--network-config-file in the same formats accepted by cluster create. These
files can describe infrastructure provisioned by your own tooling. IAM checks
use the pinned catalog contract and need Platform API read access; the cluster
does not need to exist. Neither configuration file is changed. Pass
--enable-ingress when the later cluster create will also enable ingress.

  osd preflight --project PROJECT_ID
  osd preflight --project PROJECT_ID --region us-central1 \
    --iam-config-file iam.json --network-config-file network.json
  osd preflight --project PROJECT_ID --check-iam-create  # also verify caller can run 'iam create'

This also reports Compute quota headroom and IAM/DNS usage. Pass --region to
include regional CPU, disk and address quotas. Low headroom produces warnings.
If a check cannot be verified due to missing permissions or disabled APIs, it
is reported as a warning, not a failure - this doesn't mean there is a problem,
but you should verify with your GCP administrator that the resource is correctly
configured. Only checks that positively prove a problem (disabled API, missing
permissions, drift from expected IAM) are reported as failures.
Caller IAM permissions (cloudresourcemanager.projects.testIamPermissions) are
only checked with --check-iam-create; they are not needed when IAM is
provisioned externally (e.g. Terraform) and cluster create consumes existing SAs.
It does not check physical worker capacity, routing,
NAT or firewall reachability, and does not reserve capacity.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			var err error
			switch {
			case strings.TrimSpace(effective.Project) == "":
				err = fmt.Errorf("project is required (set --project, OSD_PROJECT, or project in config)")
			case (opts.IAMConfigFile == "") != (opts.NetworkConfigFile == ""):
				err = fmt.Errorf("pass both --iam-config-file and --network-config-file to check existing infrastructure")
			case opts.EnableIngress && opts.IAMConfigFile == "":
				err = fmt.Errorf("--enable-ingress requires --iam-config-file and --network-config-file")
			case opts.IAMConfigFile != "" && effective.Region == "":
				err = fmt.Errorf("region is required when checking infrastructure (set --region, OSD_REGION, or region in config)")
			}
			if err != nil {
				return &exit.Error{Code: 2, Err: err}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			clients, _ := ctx.Value(preflight.ClientsKey{}).(preflight.Clients)
			report, err := preflight.Run(ctx, effective, *opts, cmd.ErrOrStderr(), clients)
			if err != nil {
				return err
			}
			return report.Write(cmd)
		},
	}
	cmd.Flags().StringVar(&opts.IAMConfigFile, "iam-config-file", "", "Existing IAM configuration in the cluster-create receipt format")
	cmd.Flags().StringVar(&opts.NetworkConfigFile, "network-config-file", "", "Existing network configuration in the cluster-create format")
	cmd.Flags().BoolVar(&opts.EnableIngress, "enable-ingress", false, "Check ingress wiring for cluster creation with --enable-ingress")
	cmd.Flags().BoolVar(&opts.CheckIAMCreate, "check-iam-create", false, "Check caller permissions for 'iam create' (requires resourcemanager.projects.testIamPermissions)")
	return cmd
}
