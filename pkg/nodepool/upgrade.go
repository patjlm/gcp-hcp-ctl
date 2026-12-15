package nodepool

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"
	"github.com/spf13/cobra"
	utilversion "k8s.io/apimachinery/pkg/util/version"
)

func newUpgradeCmd() *cobra.Command {
	var version, startTime, outputFmt string
	var clearStartTime bool
	var parsedStartTime time.Time
	cmd := &cobra.Command{
		Use:   "upgrade <nodepool-name>",
		Short: "Request an immediate or scheduled nodepool upgrade",
		Long: `Request an upgrade through the existing NodePool API.

The server validates the target before submitting it for installation.
Omit --start-time to preserve any existing schedule. If there is no schedule,
the upgrade is immediately eligible. Use --clear-start-time to clear a schedule.
Start times must use whole seconds; fractional seconds are not supported.

  osd nodepool upgrade workers --version 5.0.0
  osd nodepool upgrade workers --version 5.0.0 --start-time 2026-11-20T03:00:00Z
  osd nodepool upgrade workers --version 5.0.0 --clear-start-time`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.ExactArgs(1)(cmd, args); err != nil {
				return err
			}
			if version == "" {
				return fmt.Errorf("--version is required")
			}
			if err := ValidateUpgradeVersion(version); err != nil {
				return err
			}
			if cmd.Flags().Changed("start-time") {
				timestamp, err := ValidateStartTime(startTime)
				if err != nil {
					return err
				}
				parsedStartTime = timestamp
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			// Preserve omitted release settings; explicit null clears a schedule.
			var startCtx *time.Time
			if cmd.Flags().Changed("start-time") {
				startCtx = &parsedStartTime
			}
			body, err := BuildUpgradePatch(version, startCtx, clearStartTime)
			if err != nil {
				return err
			}
			client := clientFromCmd(cmd)
			updated, err := client.NodePools().Patch(cmd.Context(), client.Namespace(), args[0], body)
			if err != nil {
				return fmt.Errorf("requesting nodepool upgrade: %w", err)
			}
			if output.ParseFormat(outputFmt) != output.FormatText {
				return printNodePool(cmd.OutOrStdout(), updated, "", outputFmt)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Nodepool upgrade requested for %s (target %s).\n", args[0], version)
			return err
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "Target version (required)")
	cmd.Flags().StringVar(&startTime, "start-time", "", "Earliest upgrade start time (RFC 3339, whole seconds); omit to preserve the existing schedule")
	cmd.Flags().BoolVar(&clearStartTime, "clear-start-time", false, "Clear the existing upgrade start time (send explicit null)")
	cmd.MarkFlagsMutuallyExclusive("start-time", "clear-start-time")
	cmd.Flags().StringVarP(&outputFmt, "output", "o", "text", "Output format: text, json, yaml")
	return cmd
}

// ValidateUpgradeVersion enforces the canonical full semantic version form
// (no v prefix, no build metadata). Shared with pkg/tui.
func ValidateUpgradeVersion(version string) error {
	parsedVersion, err := utilversion.ParseSemantic(version)
	if err != nil || parsedVersion.String() != version || strings.Contains(version, "+") {
		return fmt.Errorf("--version must be a canonical full semantic version without a v prefix or build metadata")
	}
	return nil
}

// ValidateStartTime parses an RFC 3339 timestamp with whole seconds only.
// Shared with pkg/tui.
func ValidateStartTime(startTime string) (time.Time, error) {
	timestamp, err := time.Parse(time.RFC3339, startTime)
	if err != nil {
		return time.Time{}, fmt.Errorf("--start-time must be an RFC 3339 timestamp")
	}
	if strings.ContainsAny(startTime, ".,") {
		return time.Time{}, fmt.Errorf("--start-time must use whole seconds without fractional seconds")
	}
	return timestamp, nil
}

// BuildUpgradePatch renders the JSON merge patch for a nodepool release
// change. A nil startTime preserves any existing schedule; clearStartTime
// sends explicit null to clear it. Shared with pkg/tui.
func BuildUpgradePatch(version string, startTime *time.Time, clearStartTime bool) ([]byte, error) {
	release := map[string]any{"version": version}
	if startTime != nil {
		release["upgradeStartTime"] = startTime.UTC().Format(time.RFC3339)
	} else if clearStartTime {
		release["upgradeStartTime"] = nil
	}
	body, err := json.Marshal(map[string]any{"spec": map[string]any{"release": release}})
	if err != nil {
		return nil, fmt.Errorf("building upgrade patch: %w", err)
	}
	return body, nil
}
