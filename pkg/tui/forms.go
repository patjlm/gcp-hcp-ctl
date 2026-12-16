package tui

import (
	"context"
	"fmt"

	"charm.land/bubbles/v2/textinput"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/cluster"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/nodepool"
)

var machineTypePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var projectIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
var infraIDPattern = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,10}[a-z0-9])?$`)
var baseDomainPattern = regexp.MustCompile(`^(?:(?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,}|[a-zA-Z0-9-]+)$`)

func parseBool01(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "false", "f", "0", "no":
		return false, nil
	case "true", "t", "1", "yes":
		return true, nil
	}
	return false, fmt.Errorf("expected true or false")
}

func int32Field(label string) func(string) error {
	return func(s string) error {
		v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 32)
		if err != nil {
			return fmt.Errorf("%s must be an integer", label)
		}
		if v < 0 {
			return fmt.Errorf("%s must be non-negative", label)
		}
		return nil
	}
}

// zoneFieldValidate rejects zones outside the cluster's region and, once the
// async lookup has discovered the usable zones, zones outside that set. An
// empty region disables the region check (unknown cluster region).
func zoneFieldValidate(region string, opts *[]string) func(string) error {
	return func(s string) error {
		s = strings.TrimSpace(s)
		if region != "" && !strings.HasPrefix(s, region+"-") {
			return fmt.Errorf("zone must be in the cluster's region (%s-*)", region)
		}
		if opts != nil && len(*opts) > 0 && !slices.Contains(*opts, s) {
			return fmt.Errorf("unknown zone %q (choose one of: %s)", s, strings.Join(*opts, ", "))
		}
		return nil
	}
}

// subnetFieldValidate rejects subnets outside the discovered cluster-VPC set,
// once one exists. Discovery failure falls back to free text.
func subnetFieldValidate(opts *[]string) func(string) error {
	return func(s string) error {
		s = strings.TrimSpace(s)
		if s == "" {
			return fmt.Errorf("subnet is required")
		}
		if opts != nil && len(*opts) > 0 && !slices.Contains(*opts, s) {
			return fmt.Errorf("unknown subnet %q (choose one of: %s)", s, strings.Join(*opts, ", "))
		}
		return nil
	}
}

func machineTypeValidate(s string) error {
	if !machineTypePattern.MatchString(s) {
		return fmt.Errorf("machine type must match %s", machineTypePattern)
	}
	return nil
}

func enumValidate(label string, allowed ...string) func(string) error {
	return func(s string) error {
		for _, a := range allowed {
			if strings.EqualFold(s, a) {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of: %s", label, strings.Join(allowed, ", "))
	}
}

// ---------- cluster forms ----------

func openClusterEditor(m *model, c *gcpv1.Cluster) {
	fields := []formField{}
	fields = append(fields, formField{label: "Version", placeholder: emptyDash(c.Spec.Release.Version) + " (e.g. 5.0 or 5.0.4; empty keeps current)", validate: func(s string) error {
		return cluster.ValidateControlPlaneVersion(s)
	}})
	fields = append(fields, formField{label: "Endpoint access", placeholder: emptyDash(endpointAccessOf(c)) + " (Private | PublicAndPrivate; empty keeps current)", validate: enumValidate("endpoint access", "Private", "PublicAndPrivate")})
	if c.Spec.DNS == nil || c.Spec.DNS.BaseDomain == "" {
		fields = append(fields, formField{label: "Base domain", placeholder: "example.com (first-time set only; empty keeps unset)", validate: func(s string) error {
			if !baseDomainPattern.MatchString(s) {
				return fmt.Errorf("base domain must be a valid domain")
			}
			return nil
		}})
	}
	m.form = newForm("Edit cluster "+c.Name, fields, func(values map[string]string) tea.Cmd {
		return submitClusterEditCmd(m.rt, c.Name, values["Version"], values["Endpoint access"], values["Base domain"])
	})
	m.mode = modeForm
}

func endpointAccessOf(c *gcpv1.Cluster) string {
	if c.Spec.Platform.GCP == nil {
		return ""
	}
	return c.Spec.Platform.GCP.EndpointAccess
}

func openClusterUpgradeForm(m *model, c *gcpv1.Cluster) {
	m.form = newForm("Upgrade control plane "+c.Name, []formField{
		{label: "Version", placeholder: "5.0 or 5.0.4", required: true, validate: func(s string) error { return cluster.ValidateControlPlaneVersion(s) }},
	}, func(values map[string]string) tea.Cmd {
		return mutateCmd("upgrade cluster "+c.Name, func(ctx context.Context) error {
			if err := requireAPI(m.rt); err != nil {
				return err
			}
			body, err := cluster.BuildControlPlaneUpgradePatch(values["Version"])
			if err != nil {
				return err
			}
			_, err = m.rt.api.Clusters().Patch(ctx, m.rt.api.Namespace(), c.Name, body)
			return err
		})
	})
	m.mode = modeForm
}

func openUpgradePolicyForm(m *model, c *gcpv1.Cluster) {
	m.form = newForm("Set upgrade policy "+c.Name, []formField{
		{label: "Start time", placeholder: "2026-11-20T03:00:00Z", required: true},
		{label: "Duration (seconds)", placeholder: "e.g. 7200 (60–86400)", required: true, validate: func(s string) error {
			v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 32)
			if err != nil {
				return fmt.Errorf("duration must be an integer number of seconds")
			}
			if v < 60 || v > 86400 {
				return fmt.Errorf("duration must be between 60 and 86400 seconds")
			}
			return nil
		}},
		{label: "Days", placeholder: "monday,wednesday (lowercase full names)", required: true},
		{label: "Exclusions", placeholder: "name,start,end;name,start,end (optional; empty keeps current)"},
	}, func(values map[string]string) tea.Cmd {
		args := []string{"cluster", "set-upgrade-policy", c.Name, "--start-time", values["Start time"], "--duration-seconds", values["Duration (seconds)"]}
		for _, day := range strings.Split(values["Days"], ",") {
			day = strings.TrimSpace(strings.ToLower(day))
			if day != "" {
				args = append(args, "--day", day)
			}
		}
		for _, excl := range strings.Split(values["Exclusions"], ";") {
			excl = strings.TrimSpace(excl)
			if excl != "" {
				args = append(args, "--exclusion", excl)
			}
		}
		return execOsd(m.rt, args...)
	})
	m.mode = modeForm
}

// openNodePoolCreateForm builds the nodepool form. The cluster's region is
// fixed (cross-region nodepools are not supported), so the form derives it
// from the cluster spec rather than the TUI context: an async lookup lists the
// usable zones in that region and the subnets of the cluster-bound VPC — zones
// become suggestions with pick-list validation, and the Subnet field is
// prefilled when the lookup finds exactly one. Zone and Subnet accept only
// discovered values once the lookup succeeds. No region field is shown.
func openNodePoolCreateForm(m *model, c *gcpv1.Cluster) {
	region := ""
	if gcp := c.Spec.Platform.GCP; gcp != nil {
		region = gcp.Region
	}
	if region == "" {
		region = m.cfg.Region
	}
	subnetOpts := &[]string{}
	f := newForm("Create nodepool in "+c.Name, []formField{
		{label: "Name", placeholder: "workers", required: true},
		// Zone starts as a dropdown; the async lookup fills the options.
		// If the lookup fails the field degrades to a text input (see
		// convertZoneToTextField).
		{label: "Zone", choice: true, required: true},
		{label: "Subnet", placeholder: "discovering subnet…", required: true, validate: subnetFieldValidate(subnetOpts)},
		{label: "Replicas", placeholder: "2", validate: int32Field("replicas")},
		{label: "Instance type", placeholder: "n2-standard-4", validate: machineTypeValidate},
		{label: "Disk size (GB)", placeholder: "100", validate: func(s string) error {
			v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
			if err != nil || v < 20 || v > 65536 {
				return fmt.Errorf("disk size must be 20–65536 GB")
			}
			return nil
		}},
		{label: "Disk type", placeholder: "pd-balanced (pd-standard|pd-ssd|pd-balanced)", validate: enumValidate("disk type", "pd-standard", "pd-ssd", "pd-balanced")},
		{label: "Version", placeholder: "5.0.4 (optional; pins an exact release)", validate: nodepool.ValidateUpgradeVersion},
		channelField(m.cfg.Environment),
	}, func(values map[string]string) tea.Cmd {
		args := []string{"nodepool", "create", values["Name"], "--cluster", c.Name, "--zone", values["Zone"], "--subnet", values["Subnet"], "--channel-group", channelArg(values)}
		add := func(flag, value string) {
			if strings.TrimSpace(value) != "" {
				args = append(args, flag, value)
			}
		}
		add("--replicas", values["Replicas"])
		add("--instance-type", values["Instance type"])
		add("--disk-size", values["Disk size (GB)"])
		add("--disk-type", values["Disk type"])
		add("--version", values["Version"])
		return execOsd(m.rt, args...)
	})
	m.formSeq++
	f.seq = m.formSeq
	f.subnetOpts = subnetOpts
	f.hint = "Subnet: ctrl+n/ctrl+p cycle · ctrl+y accept"
	m.form = f
	m.mode = modeForm
}

// convertZoneToTextField degrades the zone dropdown to a free-text input
// when discovery fails or returns nothing, so the form stays submittable;
// the region-prefix validator is kept when the region is known.
func convertZoneToTextField(f *formField, region, placeholder string) {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = placeholder
	input.CharLimit = 512
	f.input = input
	f.choice = false
	f.options = nil
	f.index = 0
	switch region {
	case "":
		f.validate = nil
	default:
		f.validate = zoneFieldValidate(region, nil)
	}
}

func openNodePoolEditor(m *model, np *gcpv1.NodePool) {
	disk := ""
	if np.Spec.Platform.GCP != nil && np.Spec.Platform.GCP.DiskSizeGB != 0 {
		disk = fmt.Sprintf("%d", np.Spec.Platform.GCP.DiskSizeGB)
	}
	machine := ""
	if np.Spec.Platform.GCP != nil {
		machine = np.Spec.Platform.GCP.MachineType
	}
	provisioning := ""
	onHost := ""
	if np.Spec.Platform.GCP != nil {
		provisioning = np.Spec.Platform.GCP.ProvisioningModel
		onHost = np.Spec.Platform.GCP.OnHostMaintenance
	}
	m.form = newForm("Edit nodepool "+np.Name, []formField{
		{label: "Replicas", placeholder: nodepool.NodeCount(np), validate: int32Field("replicas")},
		{label: "Version", placeholder: emptyDash(np.Spec.Release.Version) + " (exact, e.g. 5.0.4; empty keeps current)", validate: nodepool.ValidateUpgradeVersion},
		{label: "Disk size (GB)", placeholder: disk, validate: func(s string) error {
			v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
			if err != nil || v < 20 || v > 65536 {
				return fmt.Errorf("disk size must be 20–65536 GB")
			}
			return nil
		}},
		{label: "Machine type", placeholder: machine, validate: machineTypeValidate},
		{label: "Provisioning model", placeholder: provisioning + " (Standard|Spot|Preemptible; empty keeps current)", validate: enumValidate("provisioning model", "Standard", "Spot", "Preemptible")},
		{label: "On host maintenance", placeholder: onHost + " (MIGRATE|TERMINATE; empty keeps current)", validate: enumValidate("on host maintenance", "MIGRATE", "TERMINATE")},
	}, func(values map[string]string) tea.Cmd {
		return submitNodePoolEditCmd(m.rt, np.Name, values)
	})
	m.mode = modeForm
}

func openClusterCreateForm(m *model) {
	m.form = newForm("Create cluster", []formField{
		{label: "Name", placeholder: "my-cluster", required: true},
		{label: "Version", placeholder: "5.0", value: "5.0", required: true},
		channelField(m.cfg.Environment),
		{label: "IAM config file", placeholder: "receipt.json (from osd iam create)", required: true},
		{label: "Network config file", placeholder: "network-output.json (from osd network create)", required: true},
		{label: "Endpoint access", placeholder: "PublicAndPrivate (Private|PublicAndPrivate)", validate: enumValidate("endpoint access", "Private", "PublicAndPrivate")},
		{label: "Enable ingress", placeholder: "false (true/false)", validate: func(s string) error { _, err := parseBool01(s); return err }},
	}, func(values map[string]string) tea.Cmd {
		args := []string{"cluster", "create", values["Name"], "--version", values["Version"], "--iam-config-file", values["IAM config file"], "--network-config-file", values["Network config file"], "--channel-group", channelArg(values)}
		if v := values["Endpoint access"]; v != "" {
			args = append(args, "--endpoint-access", v)
		}
		if enable, err := parseBool01(values["Enable ingress"]); err == nil && enable {
			args = append(args, "--enable-ingress")
		}
		return execOsd(m.rt, args...)
	})
	m.mode = modeForm
}

// ---------- role / rolebinding forms ----------

func openRoleCreateForm(m *model) {
	m.form = newForm("Create custom Role", []formField{
		{label: "Name", placeholder: "my-role", required: true},
		{label: "Permissions", placeholder: "compute.networks.get, compute.disks.list (comma-separated)", required: true},
	}, func(values map[string]string) tea.Cmd {
		permissions := splitPermissions(values["Permissions"])
		if err := validateRolePermissions(permissions); err != nil {
			return actionErrorCmd("create role: " + err.Error())
		}
		return createRoleCmd(m.rt, values["Name"], permissions)
	})
	m.mode = modeForm
}

func openRoleUpdateForm(m *model, r *gcpv1.Role) {
	m.form = newForm("Update Role "+r.Name, []formField{
		{label: "Permissions", placeholder: strings.Join(r.Spec.Permissions, ", "), required: true},
	}, func(values map[string]string) tea.Cmd {
		permissions := splitPermissions(values["Permissions"])
		if err := validateRolePermissions(permissions); err != nil {
			return actionErrorCmd("update role: " + err.Error())
		}
		return updateRolePermissionsCmd(m.rt, r.Name, permissions)
	})
	m.mode = modeForm
}

// openBindingCreateForm opens the binding-create form, prefilling the role
// reference when kind is non-empty ("PlatformRole" or "Role") and name is set.
func openBindingCreateForm(m *model, prefillKind, prefillName string) {
	platformOptions := platformRoleOptions(m)
	roleOpts := roleOptions(m)
	platformIndex := 0
	roleIndex := 0
	switch prefillKind {
	case "PlatformRole":
		for i, opt := range platformOptions {
			if opt == prefillName {
				platformIndex = i
			}
		}
	case "Role":
		for i, opt := range roleOpts {
			if opt == prefillName {
				roleIndex = i
			}
		}
	}
	formTitle := "Create RoleBinding"
	if prefillName != "" {
		formTitle = fmt.Sprintf("Create RoleBinding for %s %q", prefillKind, prefillName)
	}
	m.form = newForm(formTitle, []formField{
		{label: "Name", placeholder: "alice-cluster-viewer", required: true},
		{label: "Subject", placeholder: "alice@example.com", required: true},
		{label: "Platform role", choice: true, options: platformOptions, index: platformIndex},
		{label: "Role", choice: true, options: roleOpts, index: roleIndex},
		{label: "Condition", placeholder: `region In ["us-east1", "europe-*"] (optional)`},
	}, func(values map[string]string) tea.Cmd {
		platformRole, roleName := values["Platform role"], values["Role"]
		kind := ""
		name := ""
		switch {
		case platformRole != "" && roleName == "":
			kind, name = "PlatformRole", platformRole
		case roleName != "" && platformRole == "":
			kind, name = "Role", roleName
		default:
			return actionErrorCmd("create rolebinding: exactly one of Platform role or Role is required")
		}
		return createRoleBindingCmd(m.rt, values["Name"], values["Subject"], kind, name, values["Condition"])
	})
	m.mode = modeForm
}

func openBindingUpdateForm(m *model, b *gcpv1.RoleBinding) {
	m.form = newForm("Update RoleBinding "+b.Name, []formField{
		{label: "Subject", placeholder: b.Spec.Subject + " (empty keeps current)"},
		{label: "Role kind", placeholder: b.Spec.RoleRef.Kind + " (Role|PlatformRole; empty keeps current)", validate: enumValidate("role kind", "Role", "PlatformRole")},
		{label: "Role name", placeholder: b.Spec.RoleRef.Name + " (empty keeps current)"},
		{label: "Conditions", placeholder: `region In ["us-east1"];name In ["demo-*"] (semicolon-separated; empty keeps)`},
		{label: "Clear conditions", placeholder: "false (true/false; widens the grant)", validate: func(s string) error { _, err := parseBool01(s); return err }},
	}, func(values map[string]string) tea.Cmd {
		clear, err := parseBool01(values["Clear conditions"])
		if err != nil {
			clear = false
		}
		kind := values["Role kind"]
		name := values["Role name"]
		// Allow kind-only or name-only updates to fail loudly rather than half-apply.
		if (kind == "") != (name == "") && (b.Spec.RoleRef.Kind != "" || b.Spec.RoleRef.Name != "") {
			// Fill in the missing half from the current binding for convenience.
			if kind == "" {
				kind = b.Spec.RoleRef.Kind
			}
			if name == "" {
				name = b.Spec.RoleRef.Name
			}
		}
		return updateRoleBindingCmd(m.rt, b.Name, values["Subject"], kind, name, values["Conditions"], clear)
	})
	m.mode = modeForm
}

// ---------- installation (iam/network) forms ----------

func iamVerifyArgs(inst *installation) (string, []string) {
	for _, src := range inst.Sources {
		if strings.HasPrefix(src, "cluster:") {
			return "", []string{"iam", "verify", strings.TrimPrefix(src, "cluster:")}
		}
	}
	return "no cluster pins this installation; verification requires the Cluster that references it", nil
}

// channelField builds the release-channel dropdown shown on
// non-production; the default is "stable" and the choice affects only this
// run. On production it returns a hidden marker that newForm drops.
func channelField(env string) formField {
	if !channelPickable(env) {
		return formField{hidden: true}
	}
	return formField{label: "Channel", choice: true, required: true, options: append([]string{}, channels...)}
}

// channelArg picks the dropdown's value; defaults to stable on production.
func channelArg(values map[string]string) string {
	if v := values["Channel"]; v != "" {
		return v
	}
	return "stable"
}

func openIAMCreateForm(m *model, infraID string) {
	m.form = newForm("Create IAM installation", []formField{
		{label: "Infra ID", placeholder: "myinfra01", value: infraID, required: true, validate: func(s string) error {
			if !infraIDPattern.MatchString(s) {
				return fmt.Errorf("infra ID must match %s (max 12 chars)", infraIDPattern)
			}
			return nil
		}},
		{label: "Version", placeholder: "5.0", value: "5.0", required: true},
		channelField(m.cfg.Environment),
		{label: "OIDC issuer URL", placeholder: "(optional; defaults from discovery)"},
		{label: "Dry run", placeholder: "false (true/false)", validate: func(s string) error { _, err := parseBool01(s); return err }},
		{label: "Output file", placeholder: "(optional path for the receipt JSON)"},
	}, func(values map[string]string) tea.Cmd {
		args := []string{"iam", "create", values["Infra ID"], "--version", values["Version"], "--channel-group", channelArg(values)}
		add := func(flag, value string) {
			if strings.TrimSpace(value) != "" {
				args = append(args, flag, value)
			}
		}
		add("--oidc-issuer-url", values["OIDC issuer URL"])
		add("--output-file", values["Output file"])
		if dry, err := parseBool01(values["Dry run"]); err == nil && dry {
			args = append(args, "--dry-run")
		}
		return execOsd(m.rt, args...)
	})
	m.mode = modeForm
}

func openNetworkCreateForm(m *model, infraID string) {
	m.form = newForm("Create network installation", []formField{
		{label: "Infra ID", placeholder: "myinfra01", value: infraID, required: true, validate: func(s string) error {
			if !infraIDPattern.MatchString(s) {
				return fmt.Errorf("infra ID must match %s (max 12 chars)", infraIDPattern)
			}
			return nil
		}},
		{label: "VPC CIDR", placeholder: "10.0.0.0/24"},
		{label: "Enable public egress", placeholder: "false (true/false; creates Cloud NAT)", validate: func(s string) error { _, err := parseBool01(s); return err }},
		{label: "Dry run", placeholder: "false (true/false; print the plan, create nothing)", validate: func(s string) error { _, err := parseBool01(s); return err }},
		{label: "Output file", placeholder: "(optional path for the network config JSON)"},
	}, func(values map[string]string) tea.Cmd {
		args := []string{"network", "create", values["Infra ID"]}
		if v := values["VPC CIDR"]; v != "" {
			args = append(args, "--vpc-cidr", v)
		}
		if egress, err := parseBool01(values["Enable public egress"]); err == nil && egress {
			args = append(args, "--enable-public-egress")
		}
		if dry, err := parseBool01(values["Dry run"]); err == nil && dry {
			args = append(args, "--dry-run")
		}
		if v := values["Output file"]; v != "" {
			args = append(args, "--output-file", v)
		}
		return execOsd(m.rt, args...)
	})
	m.mode = modeForm
}

// ---------- delete confirms ----------

func openClusterDeleteConfirm(m *model, c *gcpv1.Cluster) {
	m.confirm = confirmState{
		title:        "Delete cluster " + c.Name,
		body:         []string{fmt.Sprintf("This deletes Cluster %q in project %q.", c.Name, m.rt.project), "The control plane and workers are torn down by the platform."},
		requireTyped: c.Name,
		yesLabel:     "delete",
		action:       execOsd(m.rt, "cluster", "delete", c.Name, "--confirm"),
	}
	m.mode = modeConfirm
}

func openNodePoolDeleteConfirm(m *model, np *gcpv1.NodePool) {
	m.confirm = confirmState{
		title:        "Delete nodepool " + np.Name,
		body:         []string{fmt.Sprintf("This deletes NodePool %q (cluster %q).", np.Name, np.Spec.ClusterID), fmt.Sprintf("Replicas: %s.", nodepool.NodeCount(np))},
		requireTyped: np.Name,
		yesLabel:     "delete",
		action:       execOsd(m.rt, "nodepool", "delete", np.Name, "--confirm"),
	}
	m.mode = modeConfirm
}

func openRoleDeleteConfirm(m *model, r *gcpv1.Role) {
	m.confirm = confirmState{
		title:    "Delete Role " + r.Name,
		body:     []string{"Deletes only this custom Role.", "Referencing bindings become unresolved; bindings are not deleted."},
		yesLabel: "delete",
		action:   deleteRoleCmd(m.rt, r.Name),
	}
	m.mode = modeConfirm
}

func openBindingDeleteConfirm(m *model, b *gcpv1.RoleBinding) {
	m.confirm = confirmState{
		title:    "Delete RoleBinding " + b.Name,
		body:     []string{fmt.Sprintf("Revokes the grant of %q to %s.", b.Name, b.Spec.Subject), "Independent bindings remain unchanged."},
		yesLabel: "delete",
		action:   deleteRoleBindingCmd(m.rt, b.Name),
	}
	m.mode = modeConfirm
}

func openIAMDestroyConfirm(m *model, inst *installation) {
	m.confirm = confirmState{
		title:        "Destroy IAM installation " + inst.ID,
		body:         []string{"Runs 'osd iam destroy " + inst.ID + " --yes'.", "Removes component service accounts, WIF pool/provider, custom roles and project bindings discovered from this infra ID.", "The shared worker service account itself is never deleted."},
		requireTyped: inst.ID,
		yesLabel:     "destroy",
		action:       execOsd(m.rt, "iam", "destroy", inst.ID, "--yes"),
	}
	m.mode = modeConfirm
}

func openNetworkDestroyConfirm(m *model, inst *installation) {
	m.confirm = confirmState{
		title:        "Destroy network installation " + inst.ID,
		body:         []string{"Runs 'osd network destroy " + inst.ID + " --yes'.", "Deletes Cloud NAT, Router, subnet and the VPC network in this project/region.", "Firewall rules are not deleted."},
		requireTyped: inst.ID,
		yesLabel:     "destroy",
		action:       execOsd(m.rt, "network", "destroy", inst.ID, "--yes"),
	}
	m.mode = modeConfirm
}

func openClearUpgradePolicyConfirm(m *model, c *gcpv1.Cluster) {
	m.confirm = confirmState{
		title:        "Clear upgrade policy " + c.Name,
		body:         []string{"Runs 'osd cluster clear-upgrade-policy " + c.Name + " --confirm'.", "Removes the maintenance window and all exclusions."},
		requireTyped: c.Name,
		yesLabel:     "clear",
		action:       execOsd(m.rt, "cluster", "clear-upgrade-policy", c.Name, "--confirm"),
	}
	m.mode = modeConfirm
}

// openEnableAPIsConfirm asks before enabling the required APIs the preflight
// report found disabled. Enabling APIs is a project change; it is not undone
// by this tool. The command is shown verbatim and run via the gcloud CLI.
func openEnableAPIsConfirm(m *model, names []string) {
	project := m.rt.cfg.Project
	cmd := "gcloud services enable " + strings.Join(names, " ") + " --project " + project
	args := append([]string{"services", "enable"}, names...)
	args = append(args, "--project", project)
	m.confirm = confirmState{
		title: fmt.Sprintf("Enable %d required APIs in %s", len(names), project),
		body: []string{
			"Runs: " + cmd,
			"APIs: " + strings.Join(names, ", "),
			"This is a project change; it is not undone by this tool.",
		},
		yesLabel: "enable",
		action:   execCmd(m.rt, "gcloud services enable", "gcloud", args...),
	}
	m.mode = modeConfirm
}

// openProjectForm edits the context project. Applies on submit via contextSwitchMsg.
func openProjectForm(m *model) {
	m.form = newForm("Edit project", []formField{
		{label: "Project", placeholder: m.cfg.Project, value: m.cfg.Project, required: true, validate: func(s string) error {
			if !projectIDPattern.MatchString(s) {
				return fmt.Errorf("project must match %s", projectIDPattern)
			}
			return nil
		}},
	}, func(values map[string]string) tea.Cmd {
		project := strings.TrimSpace(values["Project"])
		return func() tea.Msg { return contextSwitchMsg{project: project, region: m.cfg.Region} }
	})
	m.mode = modeForm
}

// openIAMExportForm saves the cluster-create IAM receipt for an existing,
// fully converged installation. Refuses to export anything when the
// installation does not match the plan (idempotent 'load state', not
// converge): run 'osd iam create <infra-id> --version <v>' first if needed,
// then re-export.
func openIAMExportForm(m *model, inst *installation) {
	m.form = newForm("Export IAM receipt — "+inst.ID, []formField{
		{label: "Output file", placeholder: "receipt-" + inst.ID + ".json", value: "receipt-" + inst.ID + ".json", required: true},
		{label: "Version", placeholder: "5.0", value: "5.0", required: true},
		channelField(m.cfg.Environment),
	}, func(values map[string]string) tea.Cmd {
		path := values["Output file"]
		version := values["Version"]
		return execOsd(m.rt, "iam", "export", inst.ID, "--version", version, "--channel-group", channelArg(values), "--output-file", path)
	})
	m.mode = modeForm
}

// openNetworkExportForm saves the network config JSON for an existing
// installation by describing the live VPC/subnet/router/NAT. Read-only.
func openNetworkExportForm(m *model, inst *installation) {
	m.form = newForm("Export network config — "+inst.ID, []formField{
		{label: "Output file", placeholder: "network-" + inst.ID + ".json", value: "network-" + inst.ID + ".json", required: true, validate: func(s string) error {
			if dir := filepath.Dir(s); dir != "." {
				if info, err := os.Stat(dir); err != nil || !info.IsDir() {
					return fmt.Errorf("%s is not a directory", dir)
				}
			}
			return nil
		}},
	}, func(values map[string]string) tea.Cmd {
		return exportNetworkCmd(m.rt, inst.ID, inst.Region, values["Output file"])
	})
	m.mode = modeForm
}

// openClusterFromInfraForm creates a cluster from an installation by exporting
// its IAM and network configs automatically, then running cluster create. The
// exports must succeed before cluster create starts; failure aborts.
func openClusterFromInfraForm(m *model, inst *installation) {
	m.form = newForm("Create cluster from «"+inst.ID+"»", []formField{
		{label: "Cluster name", placeholder: "my-cluster", required: true},
		{label: "Version", placeholder: "5.0", value: "5.0", required: true},
		channelField(m.cfg.Environment),
		{label: "Enable ingress", placeholder: "false (true/false)", validate: func(s string) error { _, err := parseBool01(s); return err }},
		{label: "Endpoint access", placeholder: "PublicAndPrivate (PublicAndPrivate|Private; empty = keep default)", validate: enumValidate("endpoint access", "PublicAndPrivate", "Private")},
	}, func(values map[string]string) tea.Cmd {
		clusterName := values["Cluster name"]
		version := values["Version"]
		enableIngress, _ := parseBool01(values["Enable ingress"])
		endpointAccess := values["Endpoint access"]
		return createClusterFromInfraCmd(m.rt, inst, clusterName, version, enableIngress, endpointAccess, channelArg(values))
	})
	m.mode = modeForm
}

// platformRoleOptions builds the dropdown for the PlatformRole binding field:
// "" (none) first, then the cached catalog names.
func platformRoleOptions(m *model) []string {
	out := []string{""}
	for _, p := range m.platformRoles {
		out = append(out, p.Name)
	}
	return out
}

// roleOptions builds the dropdown for the custom Role binding field.
func roleOptions(m *model) []string {
	out := []string{""}
	for _, r := range m.roles {
		out = append(out, r.Name)
	}
	return out
}
