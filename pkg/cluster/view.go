package cluster

import (
	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
)

// Shared read-model helpers so the interactive TUI (pkg/tui) renders the same
// derived state the CLI tables print. Keep these thin wrappers: the logic
// stays in cmd.go next to its tests.

// Status returns the derived phase: Pending, Progressing, Ready, Degraded or Deleting.
func Status(c *gcpv1.Cluster) string { return clusterStatus(c) }

// StatusDetail returns the phase with the condition detail appended, when any.
func StatusDetail(c *gcpv1.Cluster) string { return clusterStatusDetail(c) }

// ReleaseVersion returns the observed (or desired) release version for display.
func ReleaseVersion(c *gcpv1.Cluster) string { return releaseVersion(c) }

// TargetVersion returns the pending release intent when it differs from the
// observed version; empty otherwise.
func TargetVersion(c *gcpv1.Cluster) string { return targetVersion(c) }
