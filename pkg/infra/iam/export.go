package iam

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	gcpservices "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/services"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/wifconfigtemplate"

	"github.com/go-logr/logr"
)

// ExportOptions carries the inputs for the read-only export path.
type ExportOptions struct {
	ProjectID     string
	InfraID       string
	Version       string
	ChannelGroup  string
	OIDCIssuerURL string
	OutputFile    string
}

// ExportRefusal is returned when the installation is not fully converged. It
// carries the concrete findings and tells the caller how to converge.
type ExportRefusal struct {
	InfraID  string
	Version  string
	Findings []string
}

func (e *ExportRefusal) Error() string {
	return fmt.Sprintf("installation %q is not converged; export refused:\n  %s\nconverge first with:\n  osd iam create %s --version %s\nthen re-run:\n  osd iam export %s --version %s", e.InfraID, strings.Join(e.Findings, "\n  "), e.InfraID, e.Version, e.InfraID, e.Version)
}

func exportConverged(status ResourceStatus) bool {
	return status == ResourceExistsMatches || status == ResourceExistsUnowned
}

// Export emits the complete receipt for an existing, fully converged
// installation. It never writes to the project: every planned resource must
// already exist with the planned content. Anything else is refused with the
// findings and the converge command to run first.
func Export(ctx context.Context, cloud previewClient, services serviceChecker, versions platformapi.VersionInterface, templates wifconfigtemplate.TemplateReader, opts ExportOptions, logger logr.Logger) (*Receipt, error) {
	if services == nil {
		servicesClient, err := gcpservices.NewClient(ctx, opts.ProjectID)
		if err != nil {
			return nil, err
		}
		services = servicesClient
	}
	preview, err := (&PreviewOptions{
		ProjectID:     opts.ProjectID,
		InfraID:       opts.InfraID,
		Version:       opts.Version,
		ChannelGroup:  opts.ChannelGroup,
		OIDCIssuerURL: opts.OIDCIssuerURL,
	}).Run(ctx, cloud, services, versions, templates)
	if err != nil {
		return nil, err
	}
	findings := []string{}
	if !preview.Ready {
		findings = append(findings, preview.Blocking...)
	}
	var unconverged []string
	for _, role := range preview.CustomRoles {
		if !exportConverged(role.Status) {
			unconverged = append(unconverged, fmt.Sprintf("custom role %s: %s", role.ID, role.Status))
		}
	}
	for _, account := range preview.Accounts {
		if !exportConverged(account.Status) {
			unconverged = append(unconverged, fmt.Sprintf("service account %s: %s", account.Email, account.Status))
		}
	}
	if !exportConverged(preview.Pool.Status) {
		unconverged = append(unconverged, fmt.Sprintf("workload identity pool %s: %s", preview.Plan.WorkloadIdentityPool, preview.Pool.Status))
	}
	if !exportConverged(preview.Provider.Status) {
		unconverged = append(unconverged, fmt.Sprintf("workload identity provider %s: %s", preview.Plan.WorkloadIdentityProvider.ID, preview.Provider.Status))
	}
	findings = append(findings, unconverged...)
	// Grants: the preview enforces resources exist with matching content but
	// never reads the project IAM policy; an installation missing a planned
	// binding would still be exported as COMPLETE. Verify the grants too.
	if verifyCloud, ok := cloud.(verifyClient); ok {
		expected := newExpectedState()
		expected.add(preview.Plan)
		verification := &Verification{}
		(&VerifyOptions{ProjectID: opts.ProjectID}).checkGrants(ctx, verification, verifyCloud, expected, preview.Plan.WorkerServiceAccount)
		for _, grant := range verification.Grants {
			if grant.Status != StatusMatches {
				findings = append(findings, fmt.Sprintf("grant drift: %s as %s on %s: %s (%s)", grant.Member, grant.Role, grant.On, grant.Status, grant.Detail))
			}
		}
	}
	if len(findings) != 0 {
		return nil, &ExportRefusal{InfraID: opts.InfraID, Version: opts.Version, Findings: findings}
	}
	receipt := newReceipt(preview)
	for _, role := range preview.Plan.CustomRoles {
		receipt.record(ReceiptCustomRole, role.ID, ReceiptPreexisting, "")
	}
	for _, account := range preview.Plan.ServiceAccounts {
		existing, err := cloud.GetServiceAccountByEmail(ctx, account.Email)
		if err != nil {
			// The preview proved the account exists and matches; its unique
			// ID is recorded best-effort only.
			receipt.record(ReceiptAccount, account.Email, ReceiptPreexisting, "")
			continue
		}
		receipt.record(ReceiptAccount, account.Email, ReceiptPreexisting, existing.UniqueId)
	}
	receipt.record(ReceiptPool, preview.Plan.WorkloadIdentityPool, ReceiptPreexisting, "")
	receipt.record(ReceiptProvider, preview.Plan.WorkloadIdentityProvider.ID, ReceiptPreexisting, "")
	for _, binding := range preview.Plan.ProjectRoleBindings {
		receipt.record(ReceiptGrant, fmt.Sprintf("%s as %s", binding.Member, binding.Role), ReceiptPreexisting, "")
	}
	for _, binding := range preview.Plan.WorkloadIdentityBindings {
		receipt.record(ReceiptGrant, fmt.Sprintf("%s as %s on %s", binding.Member, binding.Role, binding.ServiceAccountEmail), ReceiptPreexisting, "")
	}
	for _, grant := range preview.Plan.WorkerServiceAccountGrants {
		receipt.record(ReceiptGrant, fmt.Sprintf("%s as %s on %s", grant.Member, grant.Role, preview.Plan.WorkerServiceAccount), ReceiptPreexisting, "")
	}
	if err := receipt.flush(ReceiptComplete, func(rc *Receipt) error { return writeReceiptFile(rc, opts.OutputFile) }, logger); err != nil {
		return nil, err
	}
	return receipt, nil
}

// writeReceiptFile writes the receipt to path (0600). When path is empty it
// writes to stdout without pretty-printing beyond indentation. This mirrors
// the file branch of CreateOptions.writeReceipt; the structured-output branch
// stays with the create path because only file export is offered.
func writeReceiptFile(r *Receipt, path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to serialize receipt: %w", err)
	}
	if path == "" {
		_, err = os.Stdout.Write(append(data, '\n'))
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("cannot write receipt file: %w", err)
	}
	return nil
}
