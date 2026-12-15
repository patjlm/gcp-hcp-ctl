package nodepool

import (
	"fmt"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
)

// Shared read-model helpers so the interactive TUI (pkg/tui) renders the same
// derived state the CLI tables print. Keep these thin wrappers: the logic
// stays in cmd.go next to its tests.

// Status returns the derived phase: Pending, Progressing, Ready, Degraded or Deleting.
func Status(np *gcpv1.NodePool) string { return nodePoolStatus(np) }

// StatusDetail returns the phase with the condition detail appended, when any.
func StatusDetail(np *gcpv1.NodePool) string { return nodePoolStatusDetail(np) }

// ObservedVersion returns the version controllers report, or "<unknown>".
func ObservedVersion(np *gcpv1.NodePool) string { return observedVersion(np) }

// TargetVersion describes a requested upgrade when it differs from the
// observed version (or is still rolling out); "-" otherwise.
func TargetVersion(np *gcpv1.NodePool) string { return targetVersion(np) }

// NodeCount returns the desired replica count as a string, or the autoscaling
// range when set.
func NodeCount(np *gcpv1.NodePool) string {
	if np.Spec.NodeCount != nil {
		return fmt.Sprintf("%d", *np.Spec.NodeCount)
	}
	if np.Spec.Autoscaling != nil {
		return fmt.Sprintf("%d-%d (auto)", np.Spec.Autoscaling.Min, np.Spec.Autoscaling.Max)
	}
	return "-"
}
