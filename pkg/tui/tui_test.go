package tui

import (
	"encoding/json"
	"fmt"
	computev1 "google.golang.org/api/compute/v1"
	iamv1 "google.golang.org/api/iam/v1"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	goruntime "runtime"
	"time"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"

	tea "charm.land/bubbletea/v2"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/services"
	installationspkg "github.com/openshift-online/gcp-hcp-ctl/pkg/infra/installations"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/preflight"
)

func TestWalkVisibleHonorsOpenState(t *testing.T) {
	child := &treeNode{key: "child", kind: kindRole}
	group := &treeNode{key: "group", kind: kindRolesGroup, expand: true, open: true, children: []*treeNode{child}}
	tree := []*treeNode{{key: "overview", kind: kindOverview}, group}

	rows := walkVisible(tree)
	if len(rows) != 3 {
		t.Fatalf("expected 3 visible rows, got %d", len(rows))
	}
	group.open = false
	rows = walkVisible(tree)
	if len(rows) != 2 {
		t.Fatalf("expected 2 visible rows when collapsed, got %d", len(rows))
	}
}

func TestIndexByKeyAndParentFallback(t *testing.T) {
	child := &treeNode{key: "child", kind: kindRole}
	parent := &treeNode{key: "parent", kind: kindRolesGroup, expand: true, open: true, children: []*treeNode{child}}
	tree := []*treeNode{parent}
	if got := indexByKey(tree, "child"); got != child {
		t.Fatalf("indexByKey did not find nested child")
	}
	if got := parentKeyOfSelection(tree, child); got != "parent" {
		t.Fatalf("parentKeyOfSelection = %q, want parent", got)
	}
	if got := parentKeyOfSelection(tree, &treeNode{key: "nope"}); got != "overview" {
		t.Fatalf("parentKeyOfSelection for unknown node = %q, want overview", got)
	}
}

func TestSplitPermissions(t *testing.T) {
	got := splitPermissions("compute.networks.get, compute.disks.list\ncompute.firewalls.list; compute.networks.use")
	want := []string{"compute.networks.get", "compute.disks.list", "compute.firewalls.list", "compute.networks.use"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("splitPermissions = %v, want %v", got, want)
	}
	if got := splitPermissions(" , ; \n"); len(got) != 0 {
		t.Fatalf("splitPermissions of separators = %v, want empty", got)
	}
}

func TestServiceAdminBindingPresent(t *testing.T) {
	mk := func(kind, name string) *gcpv1.RoleBinding {
		return &gcpv1.RoleBinding{Spec: gcpv1.RoleBindingSpec{RoleRef: gcpv1.RoleRef{Kind: kind, Name: name}}}
	}
	if serviceAdminBindingPresent(nil) {
		t.Fatalf("empty bindings must not look onboarded")
	}
	if serviceAdminBindingPresent([]*gcpv1.RoleBinding{mk("PlatformRole", "cluster-admin")}) {
		t.Fatalf("cluster-admin is not service-admin")
	}
	if serviceAdminBindingPresent([]*gcpv1.RoleBinding{mk("Role", "service-admin")}) {
		t.Fatalf("custom Role service-admin does not count as the PlatformRole")
	}
	if !serviceAdminBindingPresent([]*gcpv1.RoleBinding{mk("PlatformRole", "cluster-admin"), mk("PlatformRole", "service-admin")}) {
		t.Fatalf("PlatformRole service-admin present")
	}
}

func TestWrapHelpLine(t *testing.T) {
	lines := wrapHelpLine("alpha beta gamma delta epsilon zeta", 12)
	if len(lines) < 2 {
		t.Fatalf("expected wrapped lines, got %v", lines)
	}
	for _, l := range lines {
		if lipgloss.Width(l) > 12 {
			t.Fatalf("wrapped line longer than width: %q", l)
		}
	}
	if got := wrapHelpLine("", 10); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty input must yield one empty line, got %v", got)
	}
	// A word longer than the width is kept whole.
	if got := wrapHelpLine("supercalifragilistic", 6); len(got) != 1 {
		t.Fatalf("overlong word must not split, got %v", got)
	}
}

func TestCycleDetailView(t *testing.T) {
	if got := cycleDetailView("text"); got != "yaml" {
		t.Fatalf("text must cycle to yaml, got %q", got)
	}
	if got := cycleDetailView("yaml"); got != "json" {
		t.Fatalf("yaml must cycle to json, got %q", got)
	}
	if got := cycleDetailView("json"); got != "text" {
		t.Fatalf("json must cycle to text, got %q", got)
	}
	// Unknown values reset to yaml.
	if got := cycleDetailView(""); got != "yaml" {
		t.Fatalf("unknown value must cycle to yaml, got %q", got)
	}
}

func TestWrapLongLines(t *testing.T) {
	long := "message: " + strings.Repeat("x", 120)
	out := wrapLongLines(long, 40)
	lines := strings.Split(out, "\n")
	if len(lines) < 4 {
		t.Fatalf("expected the long line to wrap, got %v", lines)
	}
	for i, l := range lines {
		if lipgloss.Width(l) > 40 {
			t.Fatalf("line %d wider than limit: %q", i, l)
		}
	}
	// Short lines are untouched.
	short := "foo: bar"
	if got := wrapLongLines(short, 40); got != short {
		t.Fatalf("short line changed: %q", got)
	}
}

func TestMarshalObject(t *testing.T) {
	obj := &gcpv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}
	yml, err := marshalObject("yaml", obj)
	if err != nil {
		t.Fatalf("yaml marshal: %v", err)
	}
	if !strings.Contains(yml, "name: demo") {
		t.Fatalf("yaml must contain the name, got:\n%s", yml)
	}
	js, err := marshalObject("json", obj)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	if !strings.Contains(js, `"name": "demo"`) {
		t.Fatalf("json must contain the name, got:\n%s", js)
	}
}

func TestZoneFieldValidate(t *testing.T) {
	opts := &[]string{}
	v := zoneFieldValidate("us-central1", opts)
	if err := v("us-central1-a"); err != nil {
		t.Fatalf("region zone must pass: %v", err)
	}
	if err := v("europe-west1-a"); err == nil {
		t.Fatalf("out-of-region zone must fail")
	}
	*opts = []string{"us-central1-a", "us-central1-c"}
	if err := v("us-central1-b"); err == nil {
		t.Fatalf("undiscovered zone must fail once discovery is known")
	}
	if err := v("us-central1-a"); err != nil {
		t.Fatalf("discovered zone must pass: %v", err)
	}
	// Empty region disables region prefix check but membership still applies.
	v = zoneFieldValidate("", opts)
	if err := v("europe-west1-a"); err == nil {
		t.Fatalf("membership must apply regardless of region prefix")
	}
}

func TestSubnetFieldValidate(t *testing.T) {
	opts := &[]string{}
	v := subnetFieldValidate(opts)
	if err := v("anything"); err != nil {
		t.Fatalf("free text must pass before discovery: %v", err)
	}
	*opts = []string{"subnet-a"}
	if err := v("subnet-b"); err == nil {
		t.Fatalf("undiscovered subnet must fail once discovery is known")
	}
	if err := v("subnet-a"); err != nil {
		t.Fatalf("discovered subnet must pass: %v", err)
	}
}

func TestNodepoolLookupMsgApplied(t *testing.T) {
	cl := &gcpv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "demo"},
		Spec: gcpv1.ClusterSpec{
			InfraID: "patmart-test",
			Platform: gcpv1.ClusterPlatformSpec{
				GCP: &gcpv1.GCPClusterPlatform{Region: "us-central1", Network: "demo-net"},
			},
		},
	}
	cfg := &config.Config{Project: "proj", Region: "us-central1", Environment: "integration"}
	m := model{cfg: cfg, errs: sectionErr{}, focus: focusSidebar}
	openNodePoolCreateForm(&m, cl)
	if m.form.seq == 0 {
		t.Fatalf("form seq must be assigned")
	}
	m.mode = modeForm

	// Simulate a completed lookup: 2 zones, 1 subnet.
	msg := nodepoolLookupMsg{seq: m.form.seq, subnets: []string{"demo-subnet"}, zones: []string{"us-central1-a", "us-central1-b"}}
	updated, _ := m.handleActionKey("n") // no-op path check: seq matches form
	_ = updated
	// Apply the message directly through Update.
	updated, _ = m.Update(msg)
	m = updated.(model)

	zoneIdx, subnetIdx := -1, -1
	for i, f := range m.form.fields {
		switch f.label {
		case "Zone":
			zoneIdx = i
		case "Subnet":
			subnetIdx = i
		}
	}
	if zoneIdx < 0 || subnetIdx < 0 {
		t.Fatalf("expected Zone and Subnet fields")
	}
	zoneField := m.form.fields[zoneIdx]
	if !zoneField.choice {
		t.Fatalf("zone field must be a dropdown once discovery succeeds")
	}
	if got := zoneField.options; strings.Join(got, ",") != "us-central1-a,us-central1-b" {
		t.Fatalf("zone dropdown options = %v", got)
	}
	if zoneField.index != 0 {
		t.Fatalf("zone dropdown must select the first zone, got index %d", zoneField.index)
	}
	if got := m.form.values()["Zone"]; got != "us-central1-a" {
		t.Fatalf("selected zone value = %q", got)
	}
	if got := m.form.fields[subnetIdx].input.Value(); got != "demo-subnet" {
		t.Fatalf("single subnet must be prefilled, got %q", got)
	}
	// Discovery failure degrades the zone dropdown to a text input.
	fallback := model{cfg: cfg, errs: sectionErr{}, focus: focusSidebar}
	openNodePoolCreateForm(&fallback, cl)
	fallback.mode = modeForm
	u2, _ := fallback.Update(nodepoolLookupMsg{seq: fallback.form.seq, region: "us-central1", zoneErr: errTest("boom")})
	fallback = u2.(model)
	zoneF := fallback.form.fields[0]
	for i := range fallback.form.fields {
		if fallback.form.fields[i].label == "Zone" {
			zoneF = fallback.form.fields[i]
		}
	}
	if zoneF.choice {
		t.Fatalf("zone lookup failure must degrade the dropdown to a text input")
	}
	if err := zoneF.validate("europe-west1-a"); err == nil {
		t.Fatalf("degraded zone input must reject other regions")
	}
	if err := zoneF.validate("us-central1-zzz"); err != nil {
		t.Fatalf("degraded zone input must accept any zone in the cluster region, got %v", err)
	}
	// A stale seq must not touch the form.
	before := m.form.fields[subnetIdx].input.Value()
	updated, _ = m.Update(nodepoolLookupMsg{seq: m.form.seq + 99, subnets: []string{"other"}, zones: []string{"europe-west1-a"}})
	m = updated.(model)
	if got := m.form.fields[subnetIdx].input.Value(); got != before {
		t.Fatalf("stale lookup must not modify the form, got %q", got)
	}
}

func TestRenderObjectViewSmoke(t *testing.T) {
	m := model{width: 120, height: 40, detailView: "yaml", vp: viewport.New(viewport.WithWidth(116), viewport.WithHeight(36))}
	out := renderObjectView(m, &gcpv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}, "Cluster demo")
	plain := ansi.Strip(out)
	if !strings.Contains(plain, "name: demo") {
		t.Fatalf("yaml view must render the object, got:\n%s", plain)
	}
	for _, line := range strings.Split(plain, "\n") {
		if lipgloss.Width(line) > 120 {
			t.Fatalf("line exceeds panel width: %q", line)
		}
	}
	m.detailView = "json"
	out = renderObjectView(m, &gcpv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}, "Cluster demo")
	if !strings.Contains(ansi.Strip(out), `"name": "demo"`) {
		t.Fatalf("json view must render the object, got:\n%s", ansi.Strip(out))
	}
}

func TestMissingRequiredServices(t *testing.T) {
	r := &services.ReadinessReport{
		Services: []services.ReadinessCheck{
			{Name: "iamcredentials.googleapis.com"},
			{Name: "compute.googleapis.com", Passed: true},
			{Name: "dns.googleapis.com"},
		},
	}
	got := missingRequiredServices(r)
	want := []string{"iamcredentials.googleapis.com", "dns.googleapis.com"}
	if len(got) != len(want) {
		t.Fatalf("missingRequiredServices = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("missingRequiredServices[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if got := missingRequiredServices(nil); len(got) != 0 {
		t.Fatalf("nil report must yield no services, got %v", got)
	}
}

func TestEnableAPIsOrNoteOpensConfirm(t *testing.T) {
	cfg := &config.Config{Project: "patmarti-hcp-test-2", Environment: "integration"}
	m := model{cfg: cfg, rt: &runtime{cfg: cfg}}
	m.preflightReport = &preflight.Report{
		Readiness: &services.ReadinessReport{
			ProjectID: "patmarti-hcp-test-2",
			Services: []services.ReadinessCheck{
				{Name: "compute.googleapis.com"},
				{Name: "dns.googleapis.com"},
			},
		},
	}
	_, _ = enableAPIsOrNote(&m)
	if m.mode != modeConfirm {
		t.Fatalf("expected confirm modal, got mode %v", m.mode)
	}
	if m.confirm.yesLabel != "enable" {
		t.Fatalf("yesLabel = %q, want enable", m.confirm.yesLabel)
	}
	if !strings.Contains(strings.Join(m.confirm.body, "\n"), "gcloud services enable compute.googleapis.com dns.googleapis.com --project patmarti-hcp-test-2") {
		t.Fatalf("confirm body must show the exact command, got: %v", m.confirm.body)
	}
	if m.confirm.action == nil {
		t.Fatalf("confirm action must be wired")
	}

	// No failing services: no modal, status note instead.
	m = model{cfg: cfg, rt: &runtime{cfg: cfg}}
	m.preflightReport = &preflight.Report{
		Readiness: &services.ReadinessReport{
			Services: []services.ReadinessCheck{{Name: "compute.googleapis.com", Passed: true}},
		},
	}
	_, _ = enableAPIsOrNote(&m)
	if m.mode == modeConfirm {
		t.Fatalf("no failures must not open the confirm modal")
	}

	// No report at all: no modal.
	m = model{cfg: cfg, rt: &runtime{cfg: cfg}}
	_, _ = enableAPIsOrNote(&m)
	if m.mode == modeConfirm {
		t.Fatalf("no report must not open the confirm modal")
	}
}

func TestClampSidebarWidth(t *testing.T) {
	if got := clampSidebarWidth(10, 120); got != 16 {
		t.Fatalf("too-small width must clamp to 16, got %d", got)
	}
	if got := clampSidebarWidth(999, 120); got != 96 {
		t.Fatalf("too-large width must clamp to width-24, got %d", got)
	}
	if got := clampSidebarWidth(40, 120); got != 40 {
		t.Fatalf("in-range width must pass through, got %d", got)
	}
	if got := clampSidebarWidth(10, 30); got != 16 {
		t.Fatalf("narrow terminal must not shrink below min, got %d", got)
	}
}

func TestDragResizeDivider(t *testing.T) {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	api, err := platformapi.NewClientForTest("http://127.0.0.1:1", "proj")
	if err != nil {
		t.Fatalf("test client: %v", err)
	}
	m := model{
		width: 120, height: 40, spinner: sp,
		tree:  []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}},
		vp:    viewport.New(viewport.WithWidth(60), viewport.WithHeight(20)),
		focus: focusSidebar,
		errs:  sectionErr{},
		rt:    &runtime{api: api},
		cfg:   &config.Config{Project: "proj", Environment: "integration"},
	}
	// Default auto width at 120 cells is 40.
	if got := m.sidebarWidth(); got != 40 {
		t.Fatalf("default sidebar width at 120 cells = %d, want 40", got)
	}
	// Click exactly on the divider to start a drag.
	press, _ := m.handleClick(tea.MouseClickMsg{X: m.sidebarWidth(), Y: 3, Button: tea.MouseLeft})
	mm := press.(model)
	if !mm.resizing {
		t.Fatalf("press on the divider must start a resize")
	}
	// Drag the divider to x=56; width must follow.
	drag, _ := mm.handleResizeDrag(tea.MouseMotionMsg{X: 56, Y: 3, Button: tea.MouseLeft})
	mm = drag.(model)
	if got := mm.sidebarWidth(); got != 56 {
		t.Fatalf("drag to 56 must set sidebar width, got %d", got)
	}
	// Motion while not dragging is ignored.
	mm.resizing = false
	still, _ := mm.handleResizeDrag(tea.MouseMotionMsg{X: 30, Y: 3, Button: tea.MouseLeft})
	if got := still.(model).sidebarWidth(); got != 56 {
		t.Fatalf("motion without an active drag must not resize, got %d", got)
	}
	// Resume drag and shrink below min: clamps to 16.
	mm.resizing = true
	drag2, _ := mm.handleResizeDrag(tea.MouseMotionMsg{X: 2, Y: 3, Button: tea.MouseLeft})
	if got := drag2.(model).sidebarWidth(); got != 16 {
		t.Fatalf("drag below min must clamp to 16, got %d", got)
	}
	// Terminal shrink clamps an oversized dragged width.
	mm.sidebarW = 100
	mm.width = 60
	if got := mm.sidebarWidth(); got != 36 {
		t.Fatalf("dragged width must clamp to terminal width-24, got %d", got)
	}
}

func TestContextHintsInstallationView(t *testing.T) {
	inst := installationspkg.Installation{ID: "demo"}
	m := model{tree: []*treeNode{{key: "installation/demo", kind: kindInstallation, title: "demo", inst: func() *installation { c := inst; return &c }()}}, selected: 0, width: 200}
	got := ansi.Strip(m.contextHints())
	for _, want := range []string{"preflight", "create cluster", "export IAM", "destroy IAM", "enable APIs"} {
		if !strings.Contains(got, want) {
			t.Fatalf("installation view line missing %q: %q", want, got)
		}
	}
	// Global bindings belong on line 1, not the view line.
	for _, unwanted := range []string{"refresh", "quit", "help"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("view line must not contain global key %q: %q", unwanted, got)
		}
	}
}

func TestInstallationViewOffersMissingHalfOnly(t *testing.T) {
	cases := []struct {
		name       string
		sources    []string
		wantShown  []string
		wantHidden []string
	}{
		{name: "iam only", sources: []string{"iam:pools", "iam:custom-roles"}, wantShown: []string{"n create network"}, wantHidden: []string{"i create IAM"}},
		{name: "network only", sources: []string{"network:networks", "network:routers"}, wantShown: []string{"i create IAM"}, wantHidden: []string{"n create network"}},
		{name: "both", sources: []string{"iam:pools", "network:networks"}, wantHidden: []string{"i create IAM", "n create network"}},
		{name: "cluster only", sources: []string{"cluster:demo"}, wantShown: []string{"i create IAM", "n create net"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := installation{ID: "demo", Sources: tc.sources}
			m := model{tree: []*treeNode{{key: "installation/demo", kind: kindInstallation, title: "demo", inst: &inst}}, selected: 0, width: 200}
			got := ansi.Strip(m.contextHints())
			for _, want := range tc.wantShown {
				if !strings.Contains(got, want) {
					t.Fatalf("footer missing %q for %s sources: %q", want, tc.name, got)
				}
			}
			for _, unwanted := range tc.wantHidden {
				if strings.Contains(got, unwanted) {
					t.Fatalf("footer shows %q for %s sources: %q", unwanted, tc.name, got)
				}
			}
		})
	}
}

func TestRenderHelpShowsGlobalAndCurrentView(t *testing.T) {
	m := model{tree: []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}}, selected: 0, width: 100, height: 40}
	got := ansi.Strip(m.renderHelp())
	for _, want := range []string{"Global", "Overview — this view", "refresh all data", "preflight", "enable APIs"} {
		if !strings.Contains(got, want) {
			t.Fatalf("help missing %q:\n%s", want, got)
		}
	}
}

func TestPanesDoNotListKeys(t *testing.T) {
	m := model{width: 200, height: 40, errs: sectionErr{}, sainfo: map[string][]string{}, sainfoErr: map[string]error{}, vp: viewport.New(viewport.WithWidth(190), viewport.WithHeight(36))}
	inst := installation{ID: "demo", Sources: []string{"iam:pools"}}
	for _, name := range []string{"installation", "cluster", "nodepool"} {
		var out string
		switch name {
		case "installation":
			out = renderInstallationDetail(m, &inst)
		case "cluster":
			out = renderClusterDetail(m, &gcpv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "proj"}}, nil)
		default:
			out = renderNodePoolDetail(m, &gcpv1.NodePool{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "proj"}})
		}
		if strings.Contains(out, "keys:") {
			t.Fatalf("%s pane must not list key bindings, got:\n%s", name, out)
		}
	}
}

func TestChannelPickable(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want bool
	}{
		{"", false},
		{"production", false},
		{"prod", false},
		{"prd", false},
		{"integration", true},
		{"INT-something", true},
	} {
		if got := channelPickable(tc.env); got != tc.want {
			t.Errorf("channelPickable(%q) = %v, want %v", tc.env, got, tc.want)
		}
	}
}

func TestChannelFieldHiddenOnProduction(t *testing.T) {
	prod := channelField("production")
	if !prod.hidden {
		t.Fatalf("production must get the hidden marker, not a Channel field")
	}
	env := channelField("integration")
	if env.hidden || env.label != "Channel" {
		t.Fatalf("integration must get the Channel dropdown, got %+v", env)
	}
	form := newForm("Test", []formField{{label: "Name", required: true}, prod}, func(map[string]string) tea.Cmd { return nil })
	for _, field := range form.fields {
		if field.hidden || field.label == "Channel" {
			t.Fatalf("newForm must drop the hidden channel marker, got %+v", field)
		}
	}
}

func TestHandleClickActivatesSidebarOnEmptyAreaAndDivider(t *testing.T) {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	m := model{
		width: 80, height: 40, spinner: sp,
		tree:  []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}},
		vp:    viewport.New(),
		focus: focusContent,
		errs:  sectionErr{},
		rt:    &runtime{},
		cfg:   &config.Config{Project: "proj", Environment: "integration"},
	}
	m.vp.SetHeight(m.bodyHeight())

	// Click far below the last row, in the empty sidebar area.
	m2v, _ := m.handleClick(tea.MouseClickMsg{X: 5, Y: 30, Button: tea.MouseLeft})
	m2 := m2v.(model)
	if m2.focus != focusSidebar {
		t.Fatalf("click on empty sidebar must focus it, got focus %v", m2.focus)
	}

	// Click on the divider between the panes.
	m2v, _ = m.handleClick(tea.MouseClickMsg{X: m.sidebarWidth(), Y: 10, Button: tea.MouseLeft})
	m2 = m2v.(model)
	if m2.focus != focusSidebar {
		t.Fatalf("click on the divider must focus the sidebar, got focus %v", m2.focus)
	}

	// Click on the very header strip above the rows.
	m2v, _ = m.handleClick(tea.MouseClickMsg{X: 5, Y: 0, Button: tea.MouseLeft})
	m2 = m2v.(model)
	if m2.focus != focusSidebar {
		t.Fatalf("click on the sidebar header strip must focus it, got focus %v", m2.focus)
	}
}

func TestExpandCollapseSelected(t *testing.T) {
	leaf := func(key string) *treeNode { return &treeNode{key: key, kind: kindRole} }
	nested := &treeNode{key: "nested", kind: kindRolesGroup, expand: true, open: true, children: []*treeNode{leaf("nested-child")}}
	root := &treeNode{key: "root", kind: kindClustersGroup, expand: true, open: true, children: []*treeNode{leaf("child"), nested}}
	m := model{tree: []*treeNode{root}, width: 80, height: 40, errs: sectionErr{}}

	m.selected = 0
	m.collapseSelected() // root open -> close it
	if root.open {
		t.Fatalf("collapse on an open expandable row must close it")
	}
	m.expandSelected() // closed -> open it
	if !root.open {
		t.Fatalf("expand on a closed expandable row must open it")
	}
	m.expandSelected() // open -> jump to first child
	if got := m.selectedNode(); got == nil || got.key != "child" {
		t.Fatalf("expand on an open row must select its first child, got %v", got)
	}
	m.expandSelected() // leaf: no-op
	if got := m.selectedNode(); got == nil || got.key != "child" {
		t.Fatalf("expand on a leaf must stay put, got %v", got)
	}
	m.collapseSelected() // leaf -> nearest expandable ancestor (root)
	if got := m.selectedNode(); got == nil || got.key != "root" {
		t.Fatalf("collapse on a leaf must jump to the nearest expandable ancestor, got %v", got)
	}
	m.collapseSelected() // root open -> close it
	if root.open {
		t.Fatalf("collapse on an open row must close it, not jump")
	}
	// After collapsing, walkVisible hides the children.
	if rows := walkVisible(m.tree); len(rows) != 1 {
		t.Fatalf("collapsed root must hide its children, got %d rows", len(rows))
	}
}

func TestFooterGlobalLine(t *testing.T) {
	if got := footerGlobalLine(); strings.Contains(got, "focus:") {
		t.Fatalf("global footer line must not name the focus, got %q", got)
	}
	if !strings.Contains(footerGlobalLine(), "tab pane") {
		t.Fatalf("global footer line must list the pane switch, got %q", footerGlobalLine())
	}
}

func TestComputeLinks(t *testing.T) {
	content := "before " + hyperlink("https://signup.int.gcp-hcp.devshift.net/", "https://signup.int.gcp-hcp.devshift.net/", false) + " after\n" +
		"plain https://example.com/a,b here\n"
	links := computeLinks(content)
	if len(links) != 2 {
		t.Fatalf("expected 2 links, got %d: %+v", len(links), links)
	}
	for _, l := range links {
		if !strings.HasPrefix(l.url, "https://") {
			t.Fatalf("bad url %q", l.url)
		}
	}
	// First link starts after "before " (7 cells).
	if links[0].x0 != 7 {
		t.Fatalf("first link x0 = %d, want 7", links[0].x0)
	}
	if links[0].url != "https://signup.int.gcp-hcp.devshift.net/" {
		t.Fatalf("first url = %q", links[0].url)
	}
	// Second link: plain https://example.com/a,b — trailing comma trimmed? it is inside [^separators] so no.
	if links[1].url != "https://example.com/a,b" {
		t.Fatalf("second url = %q, want https://example.com/a,b", links[1].url)
	}
}

func TestHoverUnderlinesOnlyHoveredLink(t *testing.T) {
	cfg := &config.Config{Project: "proj", Environment: "integration", Region: "us-central1"}
	link := "https://signup.int.gcp-hcp.devshift.net/"
	api, err := platformapi.NewClientForTest("http://127.0.0.1:1", "proj")
	if err != nil {
		t.Fatalf("test client: %v", err)
	}
	m := model{width: 160, height: 40, cfg: cfg, errs: sectionErr{"bindings": fmt.Errorf("permission denied")}, bindings: nil, rt: &runtime{api: api, cfg: cfg, project: cfg.Project}, vp: viewport.New(viewport.WithWidth(110), viewport.WithHeight(36)),
		tree: []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}}}
	m.vp.SetYOffset(0)
	m.syncContent()
	line := m.links[0].line
	col := m.links[0].x0
	x := m.sidebarWidth() + 2 + col
	y := headerHeight + 1 + line

	plain := ansi.Strip(renderContent(m, m.selectedNode()))
	urlLine := strings.Split(plain, "\n")[line]
	if underlineStyle.Render(link) == link {
		t.Fatalf("test precondition failed: underlineStyle did not change the text")
	}

	mh, _ := m.handleHover(tea.MouseMotionMsg{X: x, Y: y})
	m2 := mh.(model)
	if m2.hoverLink != link {
		t.Fatalf("hoverLink = %q, want %q", m2.hoverLink, link)
	}
	raw := renderContent(m2, m2.selectedNode())
	if !strings.Contains(raw, underlineStyle.Render(link)) {
		t.Fatalf("hovered link must be underlined, got:\n%s", ansi.Strip(raw))
	}

	// Moving off the link clears the hover and the underline.
	mh2, _ := m2.handleHover(tea.MouseMotionMsg{X: x + ansi.StringWidth(link) + 2, Y: y})
	m3 := mh2.(model)
	if m3.hoverLink != "" {
		t.Fatalf("hoverLink must clear off-link, got %q", m3.hoverLink)
	}
	raw2 := renderContent(m3, m3.selectedNode())
	if strings.Contains(raw2, underlineStyle.Render(link)) {
		t.Fatalf("link must not be underlined when not hovered")
	}
	_ = urlLine
}

func TestLinkAtMapsScreenToContent(t *testing.T) {
	cfg := &config.Config{Project: "proj", Environment: "integration", Region: "us-central1"}
	link := "https://signup.int.gcp-hcp.devshift.net/"
	m := model{width: 160, height: 40, cfg: cfg, errs: sectionErr{}, vp: viewport.New(viewport.WithWidth(110), viewport.WithHeight(36))}
	body := "first line\nsecond line with " + hyperlink(link, link, false) + " inside\nthird line\n"
	m.vp.SetContent(body)
	m.links = computeLinks(body)

	line := m.links[0].line
	col := m.links[0].x0
	x := m.sidebarWidth() + 2 + col // border 1 + padding 1
	y := headerHeight + 1 + line    // pane bar occupies one line; YOffset = 0
	url, ok := m.linkAt(x, y)
	if !ok {
		t.Fatalf("expected a link hit at (%d,%d)", x, y)
	}
	if url != link {
		t.Fatalf("url = %q, want %q", url, link)
	}
	// Off the link on both sides.
	if _, ok := m.linkAt(x-1, y); ok {
		t.Fatalf("cell before the link must not hit")
	}
	if _, ok := m.linkAt(x+ansi.StringWidth(link), y); ok {
		t.Fatalf("cell after the link must not hit")
	}
	// YOffset scroll: line 2 scrolls out once YOffset=2.
	m.vp.SetYOffset(2)
	if _, ok := m.linkAt(x, y); ok && line-2 >= 0 {
		// link is on line 1 (index 1); with YOffset=2 it is scrolled out of view
		if y-headerHeight+2 != line {
			t.Fatalf("link should be scrolled out of the hit area")
		}
	}
}

func TestWriteClipboardPrefersNativeTool(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/log"
	fake := "#!/bin/bash\ncat > " + log + "\n"
	for _, name := range []string{"wl-copy", "xclip", "xsel"} {
		path := dir + "/" + name
		if err := os.WriteFile(path, []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// wl-copy fails (nonzero exit), xclip succeeds.
	if err := os.WriteFile(dir+"/wl-copy", []byte("#!/bin/bash\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	msg := writeClipboard("hello clipboard")()
	note, ok := msg.(noteMsg)
	if !ok {
		t.Fatalf("expected a noteMsg, got %T", msg)
	}
	if note.text != "copied to clipboard" {
		t.Fatalf("note = %q, want %q", note.text, "copied to clipboard")
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("xclip was never called (wl-copy must be skipped on failure): %v", err)
	}
	if string(data) != "hello clipboard" {
		t.Fatalf("clipboard content = %q, want hello clipboard", data)
	}
}

func TestWriteClipboardFallsBackToOSC52(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skipf("linux-only fake-tool test, got %s", goruntime.GOOS)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir) // no clipboard tools on PATH
	msg := writeClipboard("hello")()
	if msg == nil {
		t.Fatalf("OSC 52 fallback must still return a clipboard message")
	}
}

func TestOpenBindingCreateFormPrefillsRole(t *testing.T) {
	mkRole := func(name string) *gcpv1.Role {
		return &gcpv1.Role{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "proj"}}
	}
	mkPlatformRole := func(name string) *gcpv1.PlatformRole {
		return &gcpv1.PlatformRole{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}
	cfg := &config.Config{Project: "proj", Environment: "integration", Region: "us-central1"}
	m := model{cfg: cfg, rt: &runtime{cfg: cfg, project: "proj"}, roles: []*gcpv1.Role{mkRole("limited-operations")}, platformRoles: []*gcpv1.PlatformRole{mkPlatformRole("cluster-admin"), mkPlatformRole("service-admin")}}

	// From a Role view: the Role is preselected, Platform role is (none).
	openBindingCreateForm(&m, "Role", "limited-operations")
	byLabel := map[string]formField{}
	for _, f := range m.form.fields {
		byLabel[f.label] = f
	}
	if got := byLabel["Role"].options[byLabel["Role"].index]; got != "limited-operations" {
		t.Fatalf("Role preselect = %q, want limited-operations", got)
	}
	if got := byLabel["Platform role"].options[byLabel["Platform role"].index]; got != "" {
		t.Fatalf("Platform role must stay (none), got %q", got)
	}

	// From a PlatformRole view: that PlatformRole is preselected.
	openBindingCreateForm(&m, "PlatformRole", "service-admin")
	byLabel = map[string]formField{}
	for _, f := range m.form.fields {
		byLabel[f.label] = f
	}
	if got := byLabel["Platform role"].options[byLabel["Platform role"].index]; got != "service-admin" {
		t.Fatalf("Platform role preselect = %q, want service-admin", got)
	}
	if got := byLabel["Role"].options[byLabel["Role"].index]; got != "" {
		t.Fatalf("Role must stay (none), got %q", got)
	}

	// Plain open: both (none).
	openBindingCreateForm(&m, "", "")
	byLabel = map[string]formField{}
	for _, f := range m.form.fields {
		byLabel[f.label] = f
	}
	if got := byLabel["Platform role"].options[byLabel["Platform role"].index]; got != "" {
		t.Fatalf("empty open must start at (none) for Platform role, got %q", got)
	}
	if got := byLabel["Role"].options[byLabel["Role"].index]; got != "" {
		t.Fatalf("empty open must start at (none) for Role, got %q", got)
	}
}

func TestRenderSelectOptionsWindowsAndOverflowMarkers(t *testing.T) {
	opts := []string{"", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}
	form := formState{fields: []formField{{label: "X", choice: true, options: opts, index: 0}}}
	lines := renderSelectOptions(form, form.fields[0], 0)
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "↑") {
		t.Fatalf("at the top there must be no upward marker, got:\n%s", joined)
	}
	if !strings.Contains(joined, "↓ 7 more") {
		t.Fatalf("expected downward overflow marker with count, got:\n%s", joined)
	}
	if !strings.Contains(joined, "(none)") {
		t.Fatalf("empty option must render as (none), got:\n%s", joined)
	}
	// Move the selection to the middle; markers on both sides.
	form.fields[0].index = 6
	lines = renderSelectOptions(form, form.fields[0], 0)
	joined = strings.Join(lines, "\n")
	if !strings.Contains(joined, "↑") || !strings.Contains(joined, "↓") {
		t.Fatalf("middle selection must show both overflow markers, got:\n%s", joined)
	}
	// Move to the bottom; downward marker must vanish.
	form.fields[0].index = len(opts) - 1
	lines = renderSelectOptions(form, form.fields[0], 0)
	joined = strings.Join(lines, "\n")
	if strings.Contains(joined, "↓") {
		t.Fatalf("at the bottom there must be no downward marker, got:\n%s", joined)
	}
	if !strings.Contains(joined, "↑") {
		t.Fatalf("at the bottom there must be an upward marker, got:\n%s", joined)
	}
}

func TestOnboardingBlockHiddenAndShown(t *testing.T) {
	api, err := platformapi.NewClientForTest("http://127.0.0.1:1", "proj")
	if err != nil {
		t.Fatalf("test client: %v", err)
	}
	if api == nil {
		t.Fatal("test client is nil")
	}
	cfg := &config.Config{Project: "proj", Environment: "integration"}

	// No service-admin binding and a loaded (empty) binding list: the block renders.
	m := model{rt: &runtime{api: api, authAPI: api}, cfg: cfg, errs: sectionErr{}, bindings: nil}
	out := onboardingBlock(m)
	if !strings.Contains(out, "https://signup.int.gcp-hcp.devshift.net/") {
		t.Fatalf("expected onboarding signup URL, got:\n%s", out)
	}
	if !strings.Contains(out, "service-admin") {
		t.Fatalf("expected service-admin mention, got:\n%s", out)
	}

	// With a service-admin binding, the block stays hidden.
	mk := func(kind, name string) *gcpv1.RoleBinding {
		return &gcpv1.RoleBinding{Spec: gcpv1.RoleBindingSpec{RoleRef: gcpv1.RoleRef{Kind: kind, Name: name}}}
	}
	m = model{rt: &runtime{api: api, authAPI: api}, cfg: cfg, errs: sectionErr{}, bindings: []*gcpv1.RoleBinding{mk("PlatformRole", "service-admin")}}
	if block := onboardingBlock(m); block != "" {
		t.Fatalf("onboarded project must not show the block, got:\n%s", block)
	}

	// When bindings failed for a non-permission reason, absence is inconclusive; hide.
	m = model{rt: &runtime{api: api, authAPI: api}, cfg: cfg, errs: sectionErr{"bindings": fmt.Errorf("connection refused")}, bindings: nil}
	if block := onboardingBlock(m); block != "" {
		t.Fatalf("inconclusive discovery failure must not show the block, got:\n%s", block)
	}

	// When bindings cannot be listed because of permissions, that is itself the
	// signature of an un-onboarded project; the block must show the signup link.
	m = model{rt: &runtime{api: api, authAPI: api}, cfg: cfg, errs: sectionErr{"bindings": fmt.Errorf("permission denied")}, bindings: nil, preflightReport: nil}
	block := onboardingBlock(m)
	if !strings.Contains(block, "https://signup.int.gcp-hcp.devshift.net/") {
		t.Fatalf("permission-denied project must show the signup link, got:\n%s", block)
	}

	// A permission-denied platform API alone is equally indicative.
	m = model{rt: &runtime{api: api, authAPI: api}, cfg: cfg, errs: sectionErr{"api": fmt.Errorf("permission denied"), "bindings": fmt.Errorf("permission denied")}, bindings: nil}
	if block := onboardingBlock(m); !strings.Contains(block, "signup.int.gcp-hcp.devshift.net") {
		t.Fatalf("permission-denied API must show the signup link, got:\n%s", block)
	}
}

func TestHandleClickSelectsAndToggles(t *testing.T) {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	child := &treeNode{key: "cluster/child", kind: kindNodePool, title: "child"}
	parent := &treeNode{key: "cluster/parent", kind: kindCluster, title: "parent", expand: true, open: true, children: []*treeNode{child},
		cluster: &gcpv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "parent", Namespace: "proj"}, Spec: gcpv1.ClusterSpec{}}}
	api, err := platformapi.NewClientForTest("http://127.0.0.1:1", "proj")
	if err != nil {
		t.Fatalf("test client: %v", err)
	}
	m := model{
		width: 80, height: 40, spinner: sp,
		tree:  []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}, parent},
		vp:    viewport.New(),
		focus: focusContent,
		errs:  sectionErr{},
		rt:    &runtime{api: api},
		cfg:   &config.Config{Project: "proj", Environment: "integration"},
	}
	m.vp.SetHeight(m.bodyHeight())

	// Click row 0 (Overview) — selects it, keeps focus sidebar.
	m2v, _ := m.handleClick(tea.MouseClickMsg{X: 5, Y: 2, Button: tea.MouseLeft})
	m2 := m2v.(model)
	if got := m2.selectedNode(); got == nil || got.key != "overview" {
		t.Fatalf("click on row 0 selected %v, want overview", got)
	}

	// Click row 1 (expandable cluster) — selects and collapses.
	m3v, _ := m.handleClick(tea.MouseClickMsg{X: 5, Y: 3, Button: tea.MouseLeft})
	mm3 := m3v.(model)
	if got := mm3.selectedNode(); got == nil || got.key != "cluster/parent" {
		t.Fatalf("click on row 1 selected %v, want cluster/parent", got)
	}
	if mm3.tree[1].open {
		t.Fatalf("click on expandable row must toggle open=false")
	}

	// Click on the content pane focuses it.
	m4, _ := m.handleClick(tea.MouseClickMsg{X: 40, Y: 2, Button: tea.MouseLeft})
	if got := m4.(model).focus; got != focusContent {
		t.Fatalf("click on panel must set focus=content, got %v", got)
	}

	// Non-left buttons are ignored.
	m5, _ := m.handleClick(tea.MouseClickMsg{X: 5, Y: 1, Button: tea.MouseRight})
	if m5.(model).focus != focusContent {
		t.Fatalf("right click must not change focus")
	}
}

func TestHandlePasteIntoFormAndConfirm(t *testing.T) {
	form := newForm("t", []formField{{label: "Name", required: true}}, nil)
	m := model{mode: modeForm, form: form}
	m2, _ := m.handlePaste(tea.PasteMsg{Content: "alice-infra"})
	if got := m2.(model).form.fields[0].input.Value(); got != "alice-infra" {
		t.Fatalf("paste into field = %q, want alice-infra", got)
	}

	draft := model{mode: modeConfirm, confirm: confirmState{requireTyped: "prod"}}
	d2, _ := draft.handlePaste(tea.PasteMsg{Content: "pr"})
	d3, _ := d2.(model).handlePaste(tea.PasteMsg{Content: "od"})
	if got := d3.(model).confirm.typed; got != "prod" {
		t.Fatalf("typed after paste = %q, want prod", got)
	}

	// Other modes ignore paste silently.
	plain := model{mode: modeNormal}
	p2, _ := plain.handlePaste(tea.PasteMsg{Content: "x"})
	_ = p2 // must not panic
}

func TestConfirmTypedReadiness(t *testing.T) {
	c := confirmState{requireTyped: "deleteme"}
	if c.ready() {
		t.Fatal("empty typed confirmation must not be ready")
	}
	c.typed = "delete"
	if c.ready() {
		t.Fatal("partial typed confirmation must not be ready")
	}
	c.typed = "deleteme"
	if !c.ready() {
		t.Fatal("exact typed confirmation must be ready")
	}
}

func TestFormValidation(t *testing.T) {
	form := newForm("t", []formField{
		{label: "Name", required: true, validate: func(s string) error {
			if strings.Contains(s, " ") {
				return errTest("no spaces")
			}
			return nil
		}},
	}, nil)
	form.fields[0].input.SetValue("")
	if got := form.validateAll(); got != "Name is required" {
		t.Fatalf("validateAll empty = %q", got)
	}
	form.fields[0].input.SetValue("has space")
	if got := form.validateAll(); got != "no spaces" {
		t.Fatalf("validateAll invalid = %q", got)
	}
	form.fields[0].input.SetValue("ok")
	if got := form.validateAll(); got != "" {
		t.Fatalf("validateAll valid = %q, want empty", got)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func TestRenderClusterDetailSmoke(t *testing.T) {
	c := &gcpv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "demo-project", CreationTimestamp: metav1.NewTime(time.Now())},
		Spec: gcpv1.ClusterSpec{
			InfraID: "myinfra01",
			Release: gcpv1.ClusterReleaseSpec{ChannelGroup: "stable", Version: "5.0"},
			Networking: gcpv1.NetworkingSpec{
				NetworkType:    "OVNKubernetes",
				ClusterNetwork: []gcpv1.ClusterNetworkEntry{{CIDR: "10.128.0.0/14", HostPrefix: 23}},
				ServiceNetwork: []string{"172.30.0.0/16"},
				MachineNetwork: []gcpv1.MachineNetworkEntry{{CIDR: "10.0.0.0/24"}},
			},
			Platform: gcpv1.ClusterPlatformSpec{
				Type: "GCP",
				GCP:  &gcpv1.GCPClusterPlatform{ProjectID: "demo", Region: "us-central1", Network: "n", Subnet: "s", EndpointAccess: "Private"},
			},
		},
		Status: gcpv1.ClusterStatus{
			HostedClusterResult: &gcpv1.HostedClusterResult{Version: "5.0.4"},
			Conditions:          []metav1.Condition{{Type: "HostedClusterAvailable", Status: "True", Reason: "Ready", LastTransitionTime: metav1.NewTime(time.Now())}},
		},
	}
	out := renderClusterDetail(model{width: 200, height: 40, vp: viewport.New(viewport.WithWidth(180), viewport.WithHeight(36))}, c, []*gcpv1.NodePool{})
	for _, want := range []string{"Cluster demo", "myinfra01", "5.0.4", "HostedClusterAvailable", "10.128.0.0/14"} {
		if !strings.Contains(out, want) {
			t.Fatalf("cluster detail missing %q\n%s", want, out)
		}
	}
}

func TestRenderNodePoolDetailSmoke(t *testing.T) {
	np := &gcpv1.NodePool{
		ObjectMeta: metav1.ObjectMeta{Name: "workers", Namespace: "demo-project", CreationTimestamp: metav1.NewTime(time.Now())},
		Spec: gcpv1.NodePoolSpec{
			ClusterID: "demo",
			NodeCount: func() *int32 { v := int32(2); return &v }(),
			Release:   gcpv1.NodePoolReleaseSpec{ChannelGroup: "stable", Version: "5.0.4"},
			Platform: gcpv1.NodePoolPlatformSpec{
				Type: "GCP",
				GCP:  &gcpv1.GCPNodePoolPlatform{Zone: "us-central1-a", MachineType: "n2-standard-4", Subnet: "s", DiskSizeGB: 100, ProvisioningModel: "Standard"},
			},
		},
		Status: gcpv1.NodePoolStatus{Version: "5.0.4"},
	}
	out := renderNodePoolDetail(model{width: 200, height: 40, vp: viewport.New(viewport.WithWidth(180), viewport.WithHeight(36))}, np)
	for _, want := range []string{"NodePool workers", "us-central1-a", "n2-standard-4", "workers"} {
		if !strings.Contains(out, want) {
			t.Fatalf("nodepool detail missing %q\n%s", want, out)
		}
	}
}

func TestRefreshRemovesStaleClusterAndNodePool(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/clusters/gone") {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReasonNotFound,
				Code:     http.StatusNotFound,
			})
			return
		}
		if strings.Contains(r.URL.Path, "/nodepools/") {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
				Status:   metav1.StatusFailure,
				Reason:   metav1.StatusReasonNotFound,
				Code:     http.StatusNotFound,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	cfg := &config.Config{Project: "proj", Region: "us-central1", Environment: "integration"}
	api, err := platformapi.NewClientForTest(server.URL, "proj")
	if err != nil {
		t.Fatal(err)
	}
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	c := &gcpv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "gone"}}
	np := &gcpv1.NodePool{
		ObjectMeta: metav1.ObjectMeta{Name: "workers"},
		Spec:       gcpv1.NodePoolSpec{ClusterID: "gone"},
	}
	m := model{
		width: 200, height: 40, spinner: sp,
		vp: viewport.New(viewport.WithWidth(180), viewport.WithHeight(36)),

		tree: []*treeNode{
			{key: "overview", kind: kindOverview, title: "Overview"},
			{key: "clusters", kind: kindClustersGroup, title: "Clusters", expand: true, open: true, children: []*treeNode{
				{key: "cluster/gone", kind: kindCluster, title: "gone", cluster: c},
			}},
		},
		selected:       1,
		focus:          focusSidebar,
		cfg:            cfg,
		rt:             &runtime{api: api, cfg: cfg, project: cfg.Project, region: cfg.Region, environment: cfg.Environment},
		clusters:       []*gcpv1.Cluster{c},
		nodePools:      []*gcpv1.NodePool{np},
		poolsByCluster: map[string][]*gcpv1.NodePool{"gone": {np}},
		errs:           sectionErr{},
	}
	updated, _ := m.Update(targetedClusterCmd(m.rt, "gone", m.refreshGen)())
	m = updated.(model)
	if len(m.clusters) != 0 {
		t.Fatalf("stale cluster kept after 404 refresh: %v", m.clusters)
	}
	if len(m.nodePools) != 0 {
		t.Fatalf("stale nodepool kept after 404 refresh: %v", m.nodePools)
	}
}

func TestInstallationDetailShowsIAMAndNetworkTables(t *testing.T) {
	m := model{width: 200, height: 40, errs: sectionErr{}, sainfo: map[string][]string{}, sainfoErr: map[string]error{}, vp: viewport.New(viewport.WithWidth(190), viewport.WithHeight(36))}
	subnet := &computev1.Subnetwork{Name: "demo-subnet", IpCidrRange: "10.0.0.0/24", PrivateIpGoogleAccess: true}
	network := &computev1.Network{Name: "demo-network"}
	sa := &iamv1.ServiceAccount{Email: "demo-cloud-controller@p.iam.gserviceaccount.com"}
	inst := installation{ID: "demo", Sources: []string{"network:networks", "iam:service-accounts"}, Resources: []discoveredResource{
		{Kind: "network", Name: "demo-network", Item: network},
		{Kind: "subnet", Region: "us-central1", Name: "demo-subnet", Item: subnet},
		{Kind: "service-account", Name: sa.Email, Item: sa},
	}}
	out := renderInstallationDetail(m, &inst)

	for _, want := range []string{"IAM", "Network", "service-account", "demo-cloud-controller@p.iam.gserviceaccount.com", "cloud-controller", "network", "demo-network", "demo-subnet", "10.0.0.0/24 PrivateGoogleAccess=true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("installation detail missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Artifacts") {
		t.Fatalf("the artifacts list must not exist anymore:\n%s", out)
	}
}

func TestNetworkSectionFromRefreshDataset(t *testing.T) {
	subnet := &computev1.Subnetwork{
		Name:                  "demo-subnet",
		IpCidrRange:           "10.0.0.0/24",
		PrivateIpGoogleAccess: true,
		Region:                "https://www.googleapis.com/compute/v1/projects/p/regions/us-central1",
	}
	network := &computev1.Network{Name: "demo-network", CreationTimestamp: "2026-12-15T07:44:49.323-08:00"}
	router := &computev1.Router{
		Name:              "demo-router",
		CreationTimestamp: "2026-12-15T07:44:50.000-08:00",
		Region:            "https://www.googleapis.com/compute/v1/projects/p/regions/us-central1",
		Nats: []*computev1.RouterNat{
			{Name: "demo-nat", Type: "PUBLIC", NatIpAllocateOption: "AUTO_ONLY", SourceSubnetworkIpRangesToNat: "LIST_OF_SUBNETWORKS", Subnetworks: []*computev1.RouterNatSubnetworkToNat{{SourceIpRangesToNat: []string{"ALL_IP_RANGES"}}}},
		},
	}

	resources := []discoveredResource{
		{Kind: "network", Name: network.Name, Item: network},
		{Kind: "subnet", Region: "us-central1", Name: subnet.Name, Item: subnet},
		{Kind: "router", Region: "us-central1", Name: router.Name, Item: router},
	}

	render := func(cfgRegion string, resources []discoveredResource) string {
		m := model{cfg: &config.Config{Region: cfgRegion}, width: 200, height: 40}
		inst := installation{ID: "demo", Sources: []string{"network:networks"}, Resources: resources}
		var b strings.Builder
		b.WriteString("Network\n")
		networkSection(m, &inst, &b)
		return b.String()
	}

	full := render("", resources)
	for _, want := range []string{"demo-network", "created 2026-12-15", "demo-subnet", "us-central1", "10.0.0.0/24 PrivateGoogleAccess=true", "demo-router", "demo-nat", "PUBLIC", "source=ALL_IP_RANGES"} {
		if !strings.Contains(full, want) {
			t.Errorf("full egress section missing %q:\n%s", want, full)
		}
	}

	// No router/NAT rows when egress is not configured.
	noEgress := render("", []discoveredResource{
		{Kind: "network", Name: network.Name, Item: network},
		{Kind: "subnet", Region: "us-central1", Name: subnet.Name, Item: subnet},
	})
	for _, unwanted := range []string{"demo-router", "demo-nat", "Router", "NAT:"} {
		if strings.Contains(noEgress, unwanted) {
			t.Errorf("section without egress must not render %q:\n%s", unwanted, noEgress)
		}
	}

	// Router with empty nats is also no egress.
	bareRouter := *router
	bareRouter.Nats = nil
	noEgress2 := render("", []discoveredResource{
		{Kind: "network", Name: network.Name, Item: network},
		{Kind: "router", Region: "us-central1", Name: bareRouter.Name, Item: &bareRouter},
	})
	for _, unwanted := range []string{"Router", "NAT:"} {
		if strings.Contains(noEgress2, unwanted) {
			t.Errorf("router without NATs must not render %q:\n%s", unwanted, noEgress2)
		}
	}

	// Missing artifacts render <none>.
	empty := render("", []discoveredResource{})
	if !strings.Contains(empty, "<none>") {
		t.Errorf("missing artifacts must render placeholders:\n%s", empty)
	}

	// Baseline region mismatch is highlighted; unset baseline is plain.
	plain := render("europe-west1", resources)
	if !strings.Contains(plain, "≠ context region") {
		t.Errorf("mismatched baseline region must be flagged:\n%s", plain)
	}
}

func TestInstallationIAMSectionEmptyState(t *testing.T) {
	m := model{width: 200, height: 40, errs: sectionErr{}, sainfo: map[string][]string{}, sainfoErr: map[string]error{}, vp: viewport.New(viewport.WithWidth(190), viewport.WithHeight(36))}
	inst := installation{ID: "demo"}
	out := renderInstallationDetail(m, &inst)

	if !strings.Contains(out, "<none>") {
		t.Fatalf("IAM section must render <none> with no discovered IAM resources:\n%s", out)
	}
	for _, gone := range []string{"<loading…>", "<not loaded>", "ownership discovery failed"} {
		if strings.Contains(out, gone) {
			t.Fatalf("ownership machinery must be gone, found %q:\n%s", gone, out)
		}
	}
}

func TestRenderHelpClippedOnSmallScreens(t *testing.T) {
	newModel := func() model {
		return model{tree: []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}}, selected: 0, width: 80, height: 10}
	}

	// Small screen: body clipped; esc hint pinned; nothing below the fold yet.
	m := newModel()
	out := ansi.Strip(m.renderHelp())
	if !strings.Contains(out, "Global") {
		t.Fatalf("help must show the top of the body on a short screen:\n%s", out)
	}
	if !strings.Contains(out, "esc closes") && !strings.Contains(out, "scroll") {
		t.Fatalf("help must pin a footer hint:\n%s", out)
	}
	if strings.Contains(out, "? ") { // sanity: no panics mid-render
	}
	if lipgloss.Height(m.renderHelp()) > m.height {
		t.Fatalf("help must fit the screen height: %d lines > %d", lipgloss.Height(m.renderHelp()), m.height)
	}

	// helpScroll deeper into the body reveals later lines; at max scroll the
	// last body line must be visible and the footer hint pinned.
	m = newModel()
	m.helpScroll = m.helpMaxScroll()
	body := helpBody(m)
	last := ansi.Strip(strings.TrimSpace(body[len(body)-1]))
	out = ansi.Strip(m.renderHelp())
	if last != "" && !strings.Contains(out, last) {
		t.Fatalf("help must show the last body line %q at max scroll:\n%s", last, out)
	}
	for _, marker := range []string{"enable APIs", "esc closes"} {
		if !strings.Contains(out, marker) {
			t.Fatalf("help missing %q at max scroll:\n%s", marker, out)
		}
	}
	if lipgloss.Height(m.renderHelp()) > m.height {
		t.Fatalf("scrolled help must fit the screen height: %d lines > %d", lipgloss.Height(m.renderHelp()), m.height)
	}

	// Tall screens show everything, no scroll hint.
	m = newModel()
	m.height = 200
	out = ansi.Strip(m.renderHelp())
	for _, want := range []string{"Global", "Overview — this view", "esc closes"} {
		if !strings.Contains(out, want) {
			t.Fatalf("help missing %q on a tall screen:\n%s", want, out)
		}
	}
	if strings.Contains(out, "↑↓") {
		t.Fatalf("tall screen must not show the scroll hint:\n%s", out)
	}
}

func TestHelpScrollKeys(t *testing.T) {
	m := model{tree: []*treeNode{{key: "overview", kind: kindOverview, title: "Overview"}}, selected: 0, width: 80, height: 10, mode: modeHelp}

	// down increments, up decrements, end jumps to max, home resets.
	updated, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	got := updated.(model)
	if got.helpScroll != 1 {
		t.Fatalf("down must scroll help by one line, got %d", got.helpScroll)
	}
	row, _ := got.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
	if row.(model).helpScroll != 0 {
		t.Fatalf("up must undo the scroll, got %d", row.(model).helpScroll)
	}
	row, _ = got.handleKey(tea.KeyPressMsg{Code: tea.KeyEnd})
	got = row.(model)
	if got.helpScroll != got.helpMaxScroll() {
		t.Fatalf("end must jump to max scroll, got %d want %d", got.helpScroll, got.helpMaxScroll())
	}
	row, _ = got.handleKey(tea.KeyPressMsg{Code: tea.KeyHome})
	if row.(model).helpScroll != 0 {
		t.Fatalf("home must reset the scroll, got %d", row.(model).helpScroll)
	}
}
