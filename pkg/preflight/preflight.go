// Package preflight runs the read-only project/infrastructure readiness checks
// before a cluster is created. It is the single implementation behind both the
// `osd preflight` command and the preflight view in `osd tui`.
package preflight

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/auth"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/cluster"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/apierror"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/dns"
	gcpiam "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/iam"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/services"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/iam"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/iam/plan"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/network"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/internal/access"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"
	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
	"github.com/spf13/cobra"
)

type Options struct {
	IAMConfigFile     string
	NetworkConfigFile string
	EnableIngress     bool
	CheckIAMCreate    bool
}

// ClientsKey is the context key for injected clients (same semantics as the CLI used).
type ClientsKey struct{}

// Clients carries pre-built dependencies for one run; nil fields mean
// "build on demand from ADC / discovery", matching the CLI cold path.
type Clients struct {
	Readiness func(context.Context) (*services.ReadinessReport, error)
	Identity  func(context.Context) (*gcpiam.CallerIdentity, error)
	Platform  *platformapi.Client
	IAM       *gcpiam.Client
	Network   *networking.Client
	DNS       *dns.Client
}

type Check struct {
	Name   string               `json:"name"`
	Passed bool                 `json:"passed"`
	Status string               `json:"status"`
	Detail string               `json:"detail,omitempty"`
	Error  *apierror.Diagnostic `json:"error,omitempty"`
}

type Report struct {
	Project           string                     `json:"project"`
	Identity          *gcpiam.CallerIdentity     `json:"identity,omitempty"`
	IdentityWarning   string                     `json:"identityWarning,omitempty"`
	ObservedServices  []services.ReadinessCheck  `json:"observedServices,omitempty"`
	Readiness         *services.ReadinessReport  `json:"readiness,omitempty"`
	Quotas            *QuotaReport               `json:"quotas,omitempty"`
	Checks            []Check                    `json:"checks"`
	CallerPermissions *iam.CallerPermissionCheck `json:"callerPermissions,omitempty"`
	IAM               *iam.Verification          `json:"iam,omitempty"`
	Permissions       *iam.PermissionCheck       `json:"permissionSupport,omitempty"`
	Ready             bool                       `json:"ready"`
	Status            string                     `json:"status"`
}

// progressf writes a progress line when a progress writer is configured.
func progressf(w io.Writer, format string, args ...interface{}) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintf(w, format+"\n", args...)
}

func Run(ctx context.Context, effective *config.Config, o Options, progress io.Writer, clients Clients) (*Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var proposed *gcpv1.Cluster
	platform := clients.Platform
	if o.IAMConfigFile != "" {
		info, err := discovery.NewResolver().Region(ctx, effective)
		if err != nil {
			return nil, err
		}
		if info.OIDCIssuer == "" {
			return nil, discovery.EndpointRequiredError(discovery.KindOIDC, effective.Environment)
		}
		if info.PlatformAPIEndpoint == "" {
			return nil, discovery.EndpointRequiredError(discovery.KindAPI, effective.Environment)
		}
		proposed, err = cluster.LoadInfrastructureConfig(o.IAMConfigFile, o.NetworkConfigFile, effective.Project, effective.Region, info.OIDCIssuer, o.EnableIngress)
		if err != nil {
			return nil, err
		}
		if proposed.Spec.Platform.GCP.Region != effective.Region {
			return nil, fmt.Errorf("network config region %q does not match configured region %q", proposed.Spec.Platform.GCP.Region, effective.Region)
		}
		if platform == nil {
			platform, err = platformapi.NewClient(info.PlatformAPIEndpoint, effective.Project, auth.NewTokenSource(auth.PlatformAPIAudience))
			if err != nil {
				return nil, err
			}
		}
	}
	checkReadiness := clients.Readiness
	if checkReadiness == nil {
		serviceClient, err := services.NewClient(ctx, effective.Project)
		if err != nil {
			return nil, err
		}
		checkReadiness = func(ctx context.Context) (*services.ReadinessReport, error) {
			return serviceClient.CheckReadinessReport(ctx)
		}
	}
	report := &Report{Project: effective.Project, Ready: true}
	progressf(progress, "Checking project status, billing and required APIs...")
	readiness, readinessErr := checkReadiness(ctx)
	report.Readiness = readiness
	if readiness != nil {
		hasFail := false
		hasWarn := false
		for _, check := range append([]services.ReadinessCheck{readiness.Project, readiness.Billing}, readiness.Services...) {
			if check.Status == "FAIL" {
				hasFail = true
			} else if check.Status == "WARN" || check.Status == "SKIP" {
				hasWarn = true
			}
		}
		if hasFail {
			if readinessErr == nil {
				readinessErr = readiness.Err()
			}
			report.Add("Project readiness", readinessErr)
		} else if hasWarn {
			detail := "Some checks couldn't be verified - see warnings below. This doesn't mean there is a problem. Please verify with your GCP administrator that the project, billing, and required APIs are correctly configured."
			report.AddWarn("Project readiness", detail, nil)
		} else {
			report.Add("Project readiness", readinessErr)
		}
	} else {
		report.Add("Project readiness", readinessErr)
	}
	// Caller IAM permissions are only for `iam create` — not for base preflight.
	// Base preflight (no --check-iam-create) must not require cloudresourcemanager
	// testIamPermissions, which is not needed when IAM is provisioned
	// externally (e.g. Terraform) and `cluster create` consumes existing SAs.
	callerCloud := clients.IAM
	var iamClientErr error
	if callerCloud == nil {
		callerCloud, iamClientErr = gcpiam.NewClient(ctx, effective.Project)
		if o.CheckIAMCreate && iamClientErr != nil {
			report.Add("Caller IAM permissions", iamClientErr)
		}
	}
	clients.IAM = callerCloud
	if o.CheckIAMCreate && callerCloud != nil {
		progressf(progress, "Checking caller IAM permissions for resource creation...")
		callerCheck := iam.CheckCallerPermissions(ctx, callerCloud)
		report.CallerPermissions = &callerCheck
		if len(callerCheck.Warnings) != 0 && len(callerCheck.Categories) == 0 {
			report.AddWarn("Caller IAM permissions", callerCheck.Warnings[0], nil)
		} else if len(callerCheck.Blocking) != 0 {
			callerErr := fmt.Errorf("%s\n%s", strings.Join(callerCheck.Blocking, "; "), callerCheck.Remediation(effective.Project))
			report.Add("Caller IAM permissions", callerErr)
		} else {
			report.Add("Caller IAM permissions", nil)
		}
	}
	if proposed != nil {
		progressf(progress, "Checking existing IAM resources and grants...")
		cloud := callerCloud
		err := iamClientErr
		if err == nil {
			report.IAM, err = (&iam.VerifyOptions{ProjectID: effective.Project, ClusterName: "proposed infrastructure"}).VerifyConfiguration(ctx, proposed, platform.WIFConfigTemplates(), cloud)
			if err == nil && !report.IAM.InSync {
				err = fmt.Errorf("%d IAM finding(s) require attention", report.IAM.DriftCount())
			}
		}
		if err != nil && apierror.From(err) != nil {
			report.AddWarn("Existing IAM", "We couldn't verify existing IAM resources - "+err.Error()+"\n\nThis doesn't mean they are incorrect or missing. Please verify with your GCP administrator that the IAM resources match the expected configuration and that you have permission to view them.", err)
		} else {
			report.Add("Existing IAM", err)
		}
		if report.IAM != nil && report.IAM.InSync {
			progressf(progress, "Checking IAM permission support and required APIs...")
			roles := make([]plan.CustomRole, 0, len(report.IAM.Roles))
			for _, role := range report.IAM.Roles {
				roles = append(roles, plan.CustomRole{ID: role.ID, Permissions: role.ExpectedPermissions})
			}
			permissions := iam.CheckPermissions(ctx, cloud, roles)
			report.Permissions = &permissions
			var permissionErr error
			if len(permissions.Blocking) != 0 {
				permissionErr = fmt.Errorf("%s", strings.Join(permissions.Blocking, "; "))
			}
			report.Add("IAM permission support", permissionErr)
		}
		progressf(progress, "Checking existing VPC and subnet...")
		networkCloud := clients.Network
		var networkErr error
		if networkCloud == nil {
			networkCloud, networkErr = networking.NewClient(ctx, effective.Project, effective.Region)
		}
		clients.Network = networkCloud
		if networkErr == nil {
			gcp := proposed.Spec.Platform.GCP
			networkErr = network.Verify(ctx, networkCloud, gcp.Network, gcp.Subnet)
		}
		if networkErr != nil {
			diag := apierror.From(networkErr)
			if diag != nil && diag.Code == 404 {
				report.Add("Existing network", networkErr)
			} else if diag != nil {
				report.AddWarn("Existing network", "We couldn't verify the existing VPC and subnet - "+networkErr.Error()+"\n\nThis doesn't mean they are missing or incorrect. Please verify with your GCP administrator that the network exists and you have permission to view it.", networkErr)
			} else {
				report.Add("Existing network", networkErr)
			}
		} else {
			report.Add("Existing network", networkErr)
		}
	}
	progressf(progress, "Checking quota headroom and IAM/DNS usage...")
	report.CheckQuotas(ctx, effective, clients, iamClientErr)
	if o.CheckIAMCreate && callerCloud != nil {
		identify := clients.Identity
		if identify == nil {
			identify = callerCloud.CallerIdentity
		}
		var identityErr error
		report.Identity, identityErr = identify(ctx)
		if identityErr != nil {
			report.IdentityWarning = identityErr.Error()
		}
	}
	return report, nil
}

func (r *Report) Add(name string, err error) {
	check := Check{Name: name, Passed: err == nil, Status: "OK"}
	if err != nil {
		check.Status = "FAIL"
		check.Detail = err.Error()
		check.Error = apierror.From(err)
		r.Ready = false
	}
	r.Checks = append(r.Checks, check)
}

func (r *Report) AddWarn(name, detail string, err error) {
	check := Check{Name: name, Passed: true, Status: "WARN", Detail: detail, Error: apierror.From(err)}
	if detail == "" && err != nil {
		check.Detail = err.Error()
	}
	r.Checks = append(r.Checks, check)
}

// ComputeStatus derives Status (READY/INCOMPLETE/BLOCKED) from Ready and the
// recorded checks. Both the CLI writer and the TUI call it before rendering.
func (r *Report) ComputeStatus() string {
	r.Status = "READY"
	if !r.Ready {
		r.Status = "INCOMPLETE"
		for _, check := range r.Checks {
			if !check.Passed && (check.Status == "FAIL" || check.Status == "") {
				r.Status = "BLOCKED"
			}
		}
	}
	return r.Status
}

func (r *Report) Write(cmd *cobra.Command) error {
	r.ComputeStatus()
	if access.Format(cmd) != output.FormatText {
		if err := access.Structured(cmd, r); err != nil {
			return err
		}
	} else if err := r.writeText(cmd); err != nil {
		return err
	}
	if !r.Ready {
		if r.Status == "INCOMPLETE" {
			return fmt.Errorf("preflight could not verify all required checks; nothing was changed")
		}
		return fmt.Errorf("preflight checks failed; nothing was changed")
	}
	return nil
}

func (r *Report) writeText(cmd *cobra.Command) error {
	out := cmd.OutOrStdout()
	var writeErr error
	failures := 0
	warnings, skipped, info := 0, 0, 0
	useColor := output.ColorEnabled(out)
	write := func(format string, args ...interface{}) {
		if writeErr == nil {
			_, writeErr = fmt.Fprintf(out, format, args...)
		}
	}
	colorTag := func(tag string) string {
		if !useColor {
			return fmt.Sprintf("%-6s", tag)
		}
		padded := fmt.Sprintf("%-6s", tag)
		switch tag {
		case "OK", "PASS":
			return "\033[32m" + padded + "\033[0m"
		case "WARN":
			return "\033[33m" + padded + "\033[0m"
		case "SKIP", "INFO":
			return "\033[33m" + padded + "\033[0m"
		case "FAIL":
			return "\033[31m" + padded + "\033[0m"
		default:
			return padded
		}
	}
	statusLine := func(tag, detail string) {
		switch tag {
		case "FAIL":
			failures++
		case "WARN":
			warnings++
		case "SKIP":
			skipped++
		case "INFO":
			info++
		}
		tagStr := colorTag(tag)
		// Split detail into first line and rest for visual separation
		if detail == "" {
			write("  %s\n", tagStr)
			return
		}
		parts := strings.SplitN(detail, "\n", 2)
		firstLine := strings.TrimSpace(parts[0])
		write("  %s %s\n", tagStr, firstLine)
		if len(parts) > 1 {
			rest := strings.TrimSpace(parts[1])
			if rest != "" {
				for _, line := range strings.Split(rest, "\n") {
					line = strings.TrimSpace(line)
					if line == "" {
						write("\n")
						continue
					}
					if strings.HasPrefix(line, "gcloud ") {
						write("      %s\n", line)
					} else {
						write("         %s\n", line)
					}
				}
			}
		}
		// Add breathing room after WARN with multi-line exposition
		if tag == "WARN" && strings.Contains(detail, "doesn't mean") {
			write("\n")
		}
	}
	checkLine := func(passed bool, detail string) {
		tag := "OK"
		if !passed {
			tag = "FAIL"
		}
		statusLine(tag, detail)
	}
	section := func(title string) {
		if useColor {
			write("\n\033[1m%s\033[0m\n", title)
		} else {
			write("\n%s\n", title)
		}
	}
	write("%s\n", output.Header(out, fmt.Sprintf("Project %s", r.Project)))
	if r.Readiness != nil {
		for _, check := range []services.ReadinessCheck{r.Readiness.Project, r.Readiness.Billing} {
			statusLine(check.Status, check.Detail)
		}
		section("Required Google Cloud APIs")
		for _, check := range r.Readiness.Services {
			statusLine(check.Status, check.Detail)
		}
		if fix := r.Readiness.ServicesFix(); fix != "" {
			write("\n  Enable all missing APIs with:\n\n    %s\n", fix)
		}
		section("Optional Google Cloud APIs")
		for _, check := range r.Readiness.OptionalServices {
			statusLine(check.Status, check.Detail)
		}
	} else {
		for _, check := range r.Checks {
			if check.Name == "Project readiness" {
				checkLine(check.Passed, check.Detail)
			}
		}
	}
	if r.Quotas != nil {
		section(fmt.Sprintf("Compute quota headroom%s", func() string {
			if r.Quotas.Region != "" {
				return fmt.Sprintf(" (region: %s)", r.Quotas.Region)
			}
			return ""
		}()))
		for _, finding := range r.Quotas.Compute {
			statusLine(finding.Status, finding.Detail)
		}
		section("IAM and DNS usage")
		for _, finding := range r.Quotas.Objects {
			statusLine(finding.Status, finding.Detail)
		}
	}
	if r.CallerPermissions != nil {
		section("Caller IAM permissions")
		if r.Identity != nil {
			detail := r.Identity.Source
			if r.Identity.Type != "" {
				detail += " (" + r.Identity.Type + ")"
			}
			if r.Identity.Member != "" {
				statusLine("OK", "testing "+r.Identity.Member+" — "+detail)
			} else {
				statusLine("INFO", detail+"; account email unavailable")
			}
		}
		if r.IdentityWarning != "" {
			statusLine("WARN", r.IdentityWarning+"; permission results still use the configured credentials")
		}
		if len(r.CallerPermissions.Categories) > 0 {
			for _, category := range r.CallerPermissions.Categories {
				detail := fmt.Sprintf("%s (%s)", category.Name, category.Role)
				if !category.Passed {
					detail += ": missing " + strings.Join(category.Missing, ", ")
				}
				checkLine(category.Passed, detail)
			}
			remediation := r.CallerPermissions.Remediation(r.Project)
			if remediation != "" {
				// Ensure gcloud commands in remediation are on own lines
				for _, line := range strings.Split(remediation, "\n") {
					line = strings.TrimRight(line, " \n")
					if line == "" {
						write("\n")
						continue
					}
					if strings.Contains(strings.TrimSpace(line), "gcloud ") {
						write("  %s\n", strings.TrimSpace(line))
					} else {
						write("%s\n", line)
					}
				}
			}
		} else if len(r.CallerPermissions.Warnings) > 0 {
			for _, warning := range r.CallerPermissions.Warnings {
				statusLine("WARN", warning)
			}
		} else {
			for _, blocking := range r.CallerPermissions.Blocking {
				status := "SKIP"
				if r.CallerPermissions.Error != nil && r.CallerPermissions.Error.Code == 400 {
					status = "FAIL"
				}
				statusLine(status, blocking)
			}
		}
	} else {
		for _, check := range r.Checks {
			if check.Name == "Caller IAM permissions" {
				section("Caller IAM permissions")
				checkLine(check.Passed, check.Detail)
			}
		}
	}
	passedDetails := map[string]string{
		"Existing IAM":           "all IAM resources match the contract",
		"IAM permission support": "all custom-role permissions are supported",
		"Existing network":       "VPC and subnet verified",
	}
	for _, check := range r.Checks {
		if check.Name == "Project readiness" || check.Name == "Caller IAM permissions" {
			continue
		}
		section(check.Name)
		detail := check.Detail
		if check.Passed && detail == "" {
			detail = passedDetails[check.Name]
		}
		checkLine(check.Passed, detail)
	}
	if writeErr != nil {
		return writeErr
	}
	if r.IAM != nil {
		if err := iam.ReportVerification(cmd, r.IAM); err != nil {
			return err
		}
	}
	if r.Permissions != nil {
		for _, warning := range r.Permissions.Warnings {
			statusLine("WARN", warning)
		}
	}
	result := "PASS"
	resultColor := "\033[32m"
	if !r.Ready {
		resultColor = "\033[31m"
		result = fmt.Sprintf("FAIL (%d failure(s))", failures)
		if r.Status == "INCOMPLETE" {
			result = "FAIL (required checks could not be verified)"
		}
	}
	write("\n")
	if useColor {
		write("Summary: %d failure(s), %d warning(s), %d skipped, %d info\nPreflight: %s%s\033[0m\n", failures, warnings, skipped, info, resultColor, result)
	} else {
		write("Summary: %d failure(s), %d warning(s), %d skipped, %d info\nPreflight: %s\n", failures, warnings, skipped, info, result)
	}
	return writeErr
}
