package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/go-logr/logr"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/services"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	gcpnetwork "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/iam"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/network"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/role"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/rolebinding"
)

// exportInfraConfigs exports the installation's IAM receipt and network
// config into dir as receipt.json and network-output.json. It is the shared
// snapshot step for 'create cluster from infrastructure' and the installation
// preflight check. Errors name the failing stage.
func exportInfraConfigs(ctx context.Context, rt *runtime, inst *installation, dir, version, channel string) (iamFile, netFile string, err error) {
	logger := logr.FromSlogHandler(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))

	iamFile = filepath.Join(dir, "receipt.json")
	netFile = filepath.Join(dir, "network-output.json")

	// Export IAM receipt
	iamCloud, err := rt.gcpClient(ctx)
	if err != nil {
		return "", "", fmt.Errorf("export IAM: open GCP IAM client: %w", err)
	}
	iamVersions, err := rt.apiVersionClient(ctx)
	if err != nil {
		return "", "", fmt.Errorf("export IAM: open platform API: %w", err)
	}
	iamTemplates, err := rt.apiTemplatesClient(ctx)
	if err != nil {
		return "", "", fmt.Errorf("export IAM: open platform API: %w", err)
	}
	servicesClient, err := services.NewClient(ctx, rt.cfg.Project)
	if err != nil {
		return "", "", fmt.Errorf("export IAM: open services: %w", err)
	}
	preflightCtx, preflightCancel := context.WithTimeout(ctx, 2*time.Minute)
	defer preflightCancel()
	issuer, err := discovery.ResolveInstallationIssuer(preflightCtx, rt.cfg, inst.ID)
	if err != nil {
		return "", "", fmt.Errorf("resolving OIDC issuer for %s: %w", inst.ID, err)
	}
	exportReq := iam.ExportOptions{
		ProjectID:     rt.cfg.Project,
		InfraID:       inst.ID,
		Version:       version,
		ChannelGroup:  channel,
		OIDCIssuerURL: issuer,
		OutputFile:    iamFile,
	}
	if _, err := iam.Export(preflightCtx, iamCloud, servicesClient, iamVersions, iamTemplates, exportReq, logger); err != nil {
		return "", "", err
	}

	// Export network config
	netClient, err := rt.netClientFor(ctx, inst.Region)
	if err != nil {
		return "", "", fmt.Errorf("export network: open network client: %w", err)
	}
	netOut, err := network.ExportNetworkConfig(ctx, netClient, rt.cfg.Project, rt.cfg.Region, inst.ID)
	if err != nil {
		return "", "", fmt.Errorf("export network: %w", err)
	}
	netBytes, err := json.MarshalIndent(netOut, "", "  ")
	if err != nil {
		return "", "", fmt.Errorf("export network: serialize: %w", err)
	}
	if err := os.WriteFile(netFile, append(netBytes, '\n'), 0o600); err != nil {
		return "", "", fmt.Errorf("export network: write %s: %w", netFile, err)
	}
	return iamFile, netFile, nil
}

// createClusterFromInfraCmd exports IAM and network configs to a temp
// directory, then runs 'osd cluster create' against them. Both exports must
// succeed before the child starts; failure in either aborts before anything
// is created. Output streams live into the blocking overlay.
func createClusterFromInfraCmd(rt *runtime, inst *installation, clusterName, version string, enableIngress bool, endpointAccess, channel string) tea.Cmd {
	tmpDir, err := os.MkdirTemp("", "osd-create-*")
	if err != nil {
		return func() tea.Msg {
			return execDoneMsg{action: "create cluster from installation", err: fmt.Errorf("temp dir: %w", err)}
		}
	}
	// ctx lives for the whole flow.
	ctx, cancel := context.WithCancel(context.Background())
	iamFile := filepath.Join(tmpDir, "receipt.json")
	netFile := filepath.Join(tmpDir, "network-output.json")
	title := fmt.Sprintf("osd cluster create %s (installation %s)", clusterName, inst.ID)
	args := []string{"cluster", "create", clusterName,
		"--iam-config-file", iamFile,
		"--network-config-file", netFile,
		"--version", version, "--channel-group", channel}
	if enableIngress {
		args = append(args, "--enable-ingress")
	}
	if endpointAccess != "" {
		args = append(args, "--endpoint-access", endpointAccess)
	}
	full := append([]string{osdBinary()}, rt.subprocessArgs(args...)...)

	slow := func() tea.Msg {
		defer func() {
			_ = os.RemoveAll(tmpDir)
			cancel()
		}()
		if _, _, err := exportInfraConfigs(ctx, rt, inst, tmpDir, version, channel); err != nil {
			return execDoneMsg{action: title, err: err}
		}

		// Run cluster create. SIGINT is forwarded on cancel so the child can
		// flush a partial receipt; SIGKILL would skip it.
		cmd := exec.Command(full[0], full[1:]...) // #nosec G204 -- os.Executable() output, no shell
		rt.mu.Lock()
		rt.execCancel = func() {
			if cmd.Process != nil {
				_ = cmd.Process.Signal(os.Interrupt)
			}
		}
		rt.mu.Unlock()
		defer func() {
			rt.mu.Lock()
			rt.execCancel = nil
			rt.mu.Unlock()
		}()
		cmd.Stdin = nil
		pr, pw, err := os.Pipe()
		if err != nil {
			return execDoneMsg{action: title, err: err}
		}
		cmd.Stdout = pw
		cmd.Stderr = pw
		if err := cmd.Start(); err != nil {
			_ = pw.Close()
			_ = pr.Close()
			return execDoneMsg{action: title, err: err}
		}
		_ = pw.Close()

		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		stop := make(chan struct{})
		go func() {
			defer close(stop)
			for scanner.Scan() {
				rt.pushExecLine(scanner.Text())
			}
		}()
		waitErr := cmd.Wait()
		<-stop
		_ = pr.Close()
		if waitErr != nil {
			if errors.Is(waitErr, context.Canceled) {
				waitErr = fmt.Errorf("cancelled by user")
			}
			return execDoneMsg{action: title, err: waitErr}
		}
		return execDoneMsg{action: title}
	}
	return tea.Sequence(
		func() tea.Msg { return execOpenMsg{title: title} },
		slow,
	)
}

// nodepoolLookupMsg carries the discovered zones and the subnets of the
// cluster-bound VPC, both in the cluster's region. The nodepool form applies
// them: zones become suggestions plus a validated pick-list, and the subnet is
// prefilled when there is exactly one.
type nodepoolLookupMsg struct {
	seq       int
	region    string
	subnets   []string
	zones     []string
	subnetErr error
	zoneErr   error
}

// nodepoolLookupCmd lists the subnets of the cluster-bound VPC in the
// cluster's own region (never the TUI context region — nodepools are
// regional), and the usable zones in that region. Best effort: each failure
// is reported independently and the form stays fully usable.
func nodepoolLookupCmd(rt *runtime, cluster *gcpv1.Cluster, seq int) tea.Cmd {
	return func() tea.Msg {
		msg := nodepoolLookupMsg{seq: seq}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		spec := cluster.Spec.Platform.GCP
		region, network := "", ""
		if spec != nil {
			region, network = spec.Region, spec.Network
		}
		if region == "" {
			region = rt.cfg.Region
		}
		msg.region = region
		if region == "" {
			msg.subnetErr = fmt.Errorf("cluster has no region spec")
			msg.zoneErr = msg.subnetErr
			return msg
		}
		netClient, err := gcpnetwork.NewClient(ctx, rt.cfg.Project, region)
		if err != nil {
			msg.subnetErr = err
			msg.zoneErr = err
			return msg
		}

		// Zones in region (status UP).
		msg.zones, msg.zoneErr = netClient.ListZones(ctx, region)

		// Subnets in region belonging to the cluster's VPC.
		if network == "" {
			msg.subnetErr = fmt.Errorf("cluster has no GCP network")
			return msg
		}
		subnets, err := netClient.ListSubnets(ctx)
		if err != nil {
			msg.subnetErr = err
			return msg
		}
		want := lastPathSegment(network)
		for _, s := range subnets {
			if lastPathSegment(s.Network) == want {
				msg.subnets = append(msg.subnets, s.Name)
			}
		}
		sort.Strings(msg.subnets)
		return msg
	}
}

// lastPathSegment returns the final path segment of a GCP resource URL or the
// string itself when it has no slashes.
func lastPathSegment(s string) string {
	s = strings.TrimRight(s, "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// ownershipMsg carries the DiscoverTeardown result for one installation.
type ownershipMsg struct {
	id       string
	manifest *iam.TeardownManifest
	err      error
}

// netStateMsg carries the outcome of a network verify run.
type netStateMsg struct {
	kind  string // verify — used to label the outcome
	id    string
	lines []string
	err   error
}

// loadOwnershipCmd runs DiscoverTeardown (the same closure 'osd iam destroy'
// presents for confirmation) against the project, for one infra ID.
func loadOwnershipCmd(rt *runtime, infraID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		client, err := rt.gcpClient(ctx)
		if err != nil {
			return ownershipMsg{id: infraID, err: err}
		}
		manifest, err := iam.DiscoverTeardown(ctx, client, rt.project, infraID)
		if err != nil {
			return ownershipMsg{id: infraID, err: err}
		}
		return ownershipMsg{id: infraID, manifest: manifest}
	}
}

// netInfoState is the live view of the installation's subnet.
type netInfoState struct {
	Name                string // subnet name (<infra-id>-subnet)
	CIDR                string
	PrivateGoogleAccess bool
	Region              string
}

// netInfoMsg carries the outcome of loading a subnet's live details.
type netInfoMsg struct {
	id    string
	state netInfoState
	err   error
}

func netInfoCmd(rt *runtime, infraID, region string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client, err := rt.netClientFor(ctx, region)
		if err != nil {
			return netInfoMsg{id: infraID, err: err}
		}
		subnet, err := client.GetSubnet(ctx, infraID+"-subnet")
		if err != nil {
			return netInfoMsg{id: infraID, err: err}
		}
		region := subnet.Region
		if i := strings.LastIndex(strings.TrimSuffix(region, "/"), "/"); i >= 0 {
			region = region[i+1:]
		}
		return netInfoMsg{id: infraID, state: netInfoState{
			Name:                subnet.Name,
			CIDR:                subnet.IpCidrRange,
			PrivateGoogleAccess: subnet.PrivateIpGoogleAccess,
			Region:              region,
		}}
	}
}

// exportNetworkCmd writes network-<id>.json in the exact format
// 'osd network create' emits, rebuilt from the live resources the installation
// already has. Read-only: fails unless the installation is fully converged
// (network, subnet with Private Google Access, router). Never creates
// anything; advises 'osd network create' to converge first.
func exportNetworkCmd(rt *runtime, infraID, region, path string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client, err := rt.netClientFor(ctx, region)
		if err != nil {
			return actionMsg{action: "export network config", err: err}
		}
		result, err := network.ExportNetworkConfig(ctx, client, rt.cfg.Project, rt.cfg.Region, infraID)
		if err != nil {
			return actionMsg{action: "export network config", err: err}
		}
		if err := network.WriteConfig(result, path); err != nil {
			return actionMsg{action: "export network config", err: err}
		}
		return actionMsg{action: "network config saved to " + path}
	}
}

func verifyNetworkCmd(rt *runtime, infraID, region string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client, err := rt.netClientFor(ctx, region)
		if err != nil {
			return netStateMsg{id: infraID, kind: "verify", err: err}
		}
		if err := network.Verify(ctx, client, infraID+"-network", infraID+"-subnet"); err != nil {
			return netStateMsg{id: infraID, kind: "verify", err: err}
		}
		return netStateMsg{id: infraID, kind: "verify", lines: []string{"verify ok: subnet belongs to network and Private Google Access is enabled"}}
	}
}

// requireAPI returns a descriptive error when the regional platform API client
// is unavailable (degraded mode), instead of dereferencing a nil client.
func requireAPI(rt *runtime) error {
	if rt.api == nil {
		if rt.apiErr != nil {
			return fmt.Errorf("platform API unavailable: %w", rt.apiErr)
		}
		return fmt.Errorf("platform API unavailable")
	}
	return nil
}

// requireAuthAPI returns a descriptive error when the authorization endpoint
// client is unavailable, instead of dereferencing a nil client.
func requireAuthAPI(rt *runtime) error {
	return rt.requireAuthAPI()
}

// ---------- direct mutations ----------

// mutateCmd wraps a direct mutation and reports an actionMsg.
func mutateCmd(action string, fn func(context.Context) error) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := fn(ctx); err != nil {
			return actionMsg{action: action, err: err}
		}
		return actionMsg{action: action, detail: "ok"}
	}
}

func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

func submitClusterEditCmd(rt *runtime, clusterName, version, endpointAccess, baseDomain string) tea.Cmd {
	patch := map[string]any{}
	if version != "" {
		patch["spec"] = map[string]any{"release": map[string]any{"version": version}}
	}
	specOf := func() map[string]any {
		spec, _ := patch["spec"].(map[string]any)
		if spec == nil {
			spec = map[string]any{}
			patch["spec"] = spec
		}
		return spec
	}
	if endpointAccess != "" {
		specOf()["platform"] = map[string]any{"gcp": map[string]any{"endpointAccess": endpointAccess}}
	}
	if baseDomain != "" {
		spec := specOf()
		dns, _ := spec["dns"].(map[string]any)
		if dns == nil {
			dns = map[string]any{}
			spec["dns"] = dns
		}
		dns["baseDomain"] = baseDomain
	}
	return mutateCmd("edit cluster "+clusterName, func(ctx context.Context) error {
		if err := requireAPI(rt); err != nil {
			return err
		}
		body, err := jsonMarshal(patch)
		if err != nil {
			return err
		}
		_, err = rt.api.Clusters().Patch(ctx, rt.api.Namespace(), clusterName, body)
		return err
	})
}

func submitNodePoolEditCmd(rt *runtime, nodePoolName string, values map[string]string) tea.Cmd {
	spec := map[string]any{}
	if v := strings.TrimSpace(values["Replicas"]); v != "" {
		var replicas int32
		if _, err := fmt.Sscanf(v, "%d", &replicas); err != nil || replicas < 0 {
			return actionErrorCmd("edit nodepool " + nodePoolName + ": replicas must be a non-negative integer")
		}
		spec["nodeCount"] = replicas
	}
	if v := strings.TrimSpace(values["Version"]); v != "" {
		spec["release"] = map[string]any{"version": v}
	}
	gcp := map[string]any{}
	if v := strings.TrimSpace(values["Disk size (GB)"]); v != "" {
		var size int64
		if _, err := fmt.Sscanf(v, "%d", &size); err != nil || size < 20 || size > 65536 {
			return actionErrorCmd("edit nodepool " + nodePoolName + ": disk size must be 20–65536 GB")
		}
		gcp["diskSizeGB"] = size
	}
	if v := strings.TrimSpace(values["Machine type"]); v != "" {
		gcp["machineType"] = v
	}
	if v := strings.TrimSpace(values["Provisioning model"]); v != "" {
		gcp["provisioningModel"] = v
	}
	if v := strings.TrimSpace(values["On host maintenance"]); v != "" {
		gcp["onHostMaintenance"] = v
	}
	if len(gcp) > 0 {
		spec["platform"] = map[string]any{"gcp": gcp}
	}
	if len(spec) == 0 {
		return actionErrorCmd("edit nodepool " + nodePoolName + ": no changes")
	}
	return mutateCmd("edit nodepool "+nodePoolName, func(ctx context.Context) error {
		if err := requireAPI(rt); err != nil {
			return err
		}
		body, err := jsonMarshal(map[string]any{"spec": spec})
		if err != nil {
			return err
		}
		_, err = rt.api.NodePools().Patch(ctx, rt.api.Namespace(), nodePoolName, body)
		return err
	})
}

func actionErrorCmd(msg string) tea.Cmd {
	return func() tea.Msg { return actionMsg{action: msg, err: fmt.Errorf("%s", msg)} }
}

// ---------- role / rolebinding mutations ----------

func createRoleCmd(rt *runtime, name string, permissions []string) tea.Cmd {
	return mutateCmd("create role "+name, func(ctx context.Context) error {
		if err := requireAuthAPI(rt); err != nil {
			return err
		}
		ns := rt.authClient().Namespace()
		_, err := rt.authClient().Roles().Create(ctx, ns, &gcpv1.Role{
			TypeMeta:   metav1.TypeMeta{APIVersion: gcpv1.GroupVersion.String(), Kind: "Role"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       gcpv1.RoleSpec{Permissions: permissions},
		})
		return err
	})
}

func updateRolePermissionsCmd(rt *runtime, name string, permissions []string) tea.Cmd {
	return mutateCmd("update role "+name, func(ctx context.Context) error {
		if err := requireAuthAPI(rt); err != nil {
			return err
		}
		ns := rt.authClient().Namespace()
		existing, err := rt.authClient().Roles().Get(ctx, ns, name)
		if err != nil {
			return err
		}
		existing.Spec.Permissions = permissions
		_, err = rt.authClient().Roles().Update(ctx, ns, name, existing)
		return err
	})
}

func deleteRoleCmd(rt *runtime, name string) tea.Cmd {
	return mutateCmd("delete role "+name, func(ctx context.Context) error {
		if err := requireAuthAPI(rt); err != nil {
			return err
		}
		return rt.authClient().Roles().Delete(ctx, rt.authClient().Namespace(), name)
	})
}

func createRoleBindingCmd(rt *runtime, name, subject, roleKind, roleName, condition string) tea.Cmd {
	email, err := rolebinding.NormalizeEmail(subject)
	if err != nil {
		return actionErrorCmd("create rolebinding " + name + ": invalid subject email")
	}
	var conditions []gcpv1.RoleBindingRequirement
	if strings.TrimSpace(condition) != "" {
		parsed, err := rolebinding.ParseConditions([]string{condition})
		if err != nil {
			return actionErrorCmd("create rolebinding " + name + ": " + err.Error())
		}
		conditions = parsed
	}
	return mutateCmd("create rolebinding "+name, func(ctx context.Context) error {
		if err := requireAuthAPI(rt); err != nil {
			return err
		}
		ns := rt.authClient().Namespace()
		_, err := rt.authClient().RoleBindings().Create(ctx, ns, &gcpv1.RoleBinding{
			TypeMeta:   metav1.TypeMeta{APIVersion: gcpv1.GroupVersion.String(), Kind: "RoleBinding"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: gcpv1.RoleBindingSpec{
				Subject:    email,
				RoleRef:    gcpv1.RoleRef{Kind: roleKind, Name: roleName, APIGroup: gcpv1.GroupVersion.Group},
				Conditions: conditions,
			},
		})
		return err
	})
}

func updateRoleBindingCmd(rt *runtime, name, subject, roleKind, roleName, conditions string, clearConditions bool) tea.Cmd {
	var reqs []gcpv1.RoleBindingRequirement
	condInput := strings.TrimSpace(conditions)
	switch {
	case clearConditions && condInput != "":
		return actionErrorCmd("update rolebinding " + name + ": --clear-conditions and --conditions are mutually exclusive")
	case condInput != "":
		parsed, err := rolebinding.ParseConditions(strings.Split(condInput, ";"))
		if err != nil {
			return actionErrorCmd("update rolebinding " + name + ": " + err.Error())
		}
		if len(parsed) == 0 {
			return actionErrorCmd("update rolebinding " + name + ": conditions must not be empty")
		}
		reqs = parsed
	}
	patch, err := rolebinding.BuildRoleBindingPatch(subject, roleKind, roleName, reqs, clearConditions)
	if err != nil {
		return actionErrorCmd("update rolebinding " + name + ": " + err.Error())
	}
	return mutateCmd("update rolebinding "+name, func(ctx context.Context) error {
		if err := requireAuthAPI(rt); err != nil {
			return err
		}
		_, err := rt.authClient().RoleBindings().Patch(ctx, rt.authClient().Namespace(), name, patch)
		return err
	})
}

func deleteRoleBindingCmd(rt *runtime, name string) tea.Cmd {
	return mutateCmd("delete rolebinding "+name, func(ctx context.Context) error {
		if err := requireAuthAPI(rt); err != nil {
			return err
		}
		return rt.authClient().RoleBindings().Delete(ctx, rt.authClient().Namespace(), name)
	})
}

func validateRolePermissions(permissions []string) error {
	return role.ValidatePermissions(permissions)
}

func splitPermissions(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == ';' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
