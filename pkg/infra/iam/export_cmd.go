package iam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/auth"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	gcpiam "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/iam"
	gcpservices "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/services"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	"github.com/go-logr/logr"
)

// NewExportCommand emits the complete receipt for an existing, fully
// converged installation. Read-only: it never creates resources. Exits
// non-zero with the preflight findings when the installation is not
// converged, advising 'osd iam create' first.
func NewExportCommand(effective *config.Config) *cobra.Command {
	opts := &ExportOptions{}
	cmd := &cobra.Command{
		Use:   "export <infra-id> [--version X] [--output-file path]",
		Short: "Export the IAM receipt of an existing, fully converged installation",
		Long: `Export the IAM receipt for an existing, fully converged installation.

Read-only: every planned resource must already exist with the planned content.
If anything is missing, drifted or conflicting, the export fails with the
findings and the command to run first:

  osd iam create <infra-id> --version <version>

The receipt format is identical to 'osd iam create' output; the file is the
--iam-config-file input of 'osd cluster create'.`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.InfraID = args[0]
			opts.ProjectID, _ = cmd.Flags().GetString("project")
			opts.Version, _ = cmd.Flags().GetString("version")
			opts.ChannelGroup, _ = cmd.Flags().GetString("channel-group")
			opts.OIDCIssuerURL, _ = cmd.Flags().GetString("oidc-issuer-url")
			opts.OutputFile, _ = cmd.Flags().GetString("output-file")
			region, _ := cmd.Flags().GetString("region")
			if region != "" {
				effective.Region = region
			}

			if opts.ProjectID == "" {
				return fmt.Errorf("--project is required (or set OSD_PROJECT)")
			}
			if opts.Version == "" {
				return fmt.Errorf("--version is required (e.g. 5.0)")
			}

			// Resolve the OIDC issuer the same way create does; the resolved
			// URL is used for the plan, which pins the contract content.
			if err := resolveOIDCIssuerURLForExport(cmd.Context(), effective, discovery.NewResolver(), opts); err != nil {
				return err
			}
			// Freeze the release early so the printed error is meaningful.
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			info, err := discovery.NewResolver().Region(ctx, effective)
			if err != nil {
				return err
			}
			if info.PlatformAPIEndpoint == "" {
				return discovery.EndpointRequiredError(discovery.KindAPI, effective.Environment)
			}
			platform, err := platformapi.NewClient(info.PlatformAPIEndpoint, opts.ProjectID, auth.NewTokenSource(auth.PlatformAPIAudience))
			if err != nil {
				return err
			}
			cloud, err := gcpiam.NewClient(ctx, opts.ProjectID)
			if err != nil {
				return err
			}
			servicesClient, err := gcpservices.NewClient(ctx, opts.ProjectID)
			if err != nil {
				return err
			}
			logger := logr.FromSlogHandler(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

			version, err := resolveVersion(ctx, platform, opts.Version, opts.ChannelGroup)
			if err != nil {
				return err
			}
			opts.Version = version

			// Export never writes; converge first with 'osd iam create' if needed.
			receipt, err := Export(ctx, cloud, servicesClient, platform.Versions(), platform.WIFConfigTemplates(), *opts, logger)
			if err != nil {
				var refusal *ExportRefusal
				if errors.As(err, &refusal) {
					_ = refusal
				}
				return err
			}
			_ = receipt // receipt already written by writeReceiptFile
			return nil
		},
	}
	cmd.Flags().StringVar(&opts.Version, "version", "", "OpenShift major.minor version to export (e.g. 5.0)")
	cmd.Flags().StringVar(&opts.ChannelGroup, "channel-group", "stable", "Channel group: stable, fast, candidate, eus")
	cmd.Flags().StringVar(&opts.OIDCIssuerURL, "oidc-issuer-url", "", "OIDC issuer URL for the installation (defaults to discovery)")
	cmd.Flags().StringVar(&opts.OutputFile, "output-file", "", "Path to write the JSON receipt to (default: stdout)")

	// reuse hidden semantics like create
	_ = cmd.Flags().MarkHidden("channel-group")
	_ = cmd.Flags().MarkHidden("oidc-issuer-url")
	return cmd
}

func resolveOIDCIssuerURLForExport(ctx context.Context, effective *config.Config, resolver *discovery.Resolver, opts *ExportOptions) error {
	if opts.OIDCIssuerURL != "" {
		return nil
	}
	info, err := resolver.Region(ctx, effective)
	if err != nil {
		return err
	}
	if info.OIDCIssuer == "" {
		return discovery.EndpointRequiredError(discovery.KindOIDC, effective.Environment)
	}
	opts.OIDCIssuerURL = fmt.Sprintf("%s/%s", strings.TrimRight(info.OIDCIssuer, "/"), opts.InfraID)
	return nil
}

func resolveVersion(ctx context.Context, platform *platformapi.Client, requested, channelGroup string) (string, error) {
	return platformapi.ResolveVersion(ctx, platform.Versions(), requested, channelGroup)
}
