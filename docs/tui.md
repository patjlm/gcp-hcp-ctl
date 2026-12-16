# osd tui

Interactive terminal UI equivalent of the CLI: `osd tui`.

## Preflight

`pkg/preflight` holds the single implementation of the `osd preflight` engine
(used by both the CLI and the TUI). It checks, read-only: project status,
billing, required Google Cloud APIs, Compute quota headroom (regional and
project), IAM/DNS usage, and — with `--iam-config-file`/`--network-config-file`
— the wiring of existing infrastructure against the pinned catalog contract.
The CLI renders text or JSON from the same `preflight.Report` the TUI renders
natively. In the TUI there is no separate page; the check lives in two key
bindings, and the report renders inline at the bottom of the pane:

- `P` on the **Overview** item runs the default project check (`osd preflight`).
- `P` on an **installation** runs the same engine against a snapshot of that
  installation: its IAM receipt and network config are exported to temp files
  on the fly (same converters as `E` / `W` and `c` create cluster), then the
  wiring is checked against the pinned contract. One prompt: the catalog
  version (default `5.0`, like `osd iam export`). Like `osd iam export`, this
  requires the installation to be converged; on refusal the findings and the
  exact `osd iam create <id> --version <v>` command are shown inline. The
  engine cannot check a network-only installation (the IAM half of the
  check is required by the engine's design); the project check remains
  available on the Overview for that case.

The report status (READY/BLOCKED/INCOMPLETE) is derived by
`Report.ComputeStatus()` and shown at the top of the block. For arbitrary
config files, the CLI remains available: `osd preflight --iam-config-file X
--network-config-file Y`.

## Architecture

The TUI is `pkg/tui`, a [Bubble Tea v2](https://charm.land/bubbletea/v2) application
registered as the `tui` subcommand. It deliberately reuses the CLI codebase:

- **Platform API / GCP reads and simple patches** call the same clients the CLI uses
  (`pkg/platformapi`, `pkg/gcp/iam`, `pkg/gcp/networking`). No HTTP logic is duplicated.
- **Window title**: the terminal title (and the left half of the header) is
  `osd [env] | (p)roject:<name> - (r)egion:<name>`; the environment is shown only
  outside production and `<none>` is used when unset — so production sessions show
  plain `osd | (p)roject:...`.
- **Patch payloads and validation** are shared with the CLI: `nodepool.BuildScalePatch`,
  `nodepool.BuildUpgradePatch`, `nodepool.ValidateUpgradeVersion`,
  `cluster.ValidateControlPlaneVersion`, `cluster.BuildControlPlaneUpgradePatch`,
  `role.ValidatePermissions`, `rolebinding.ParseConditions` / `rolebinding.FormatCondition`.
- **Derived display state** (status, versions, ages) uses the exported
  `cluster.Status` / `cluster.ReleaseVersion` / `nodepool.Status` / … wrappers
  (`pkg/cluster/view.go`, `pkg/nodepool/view.go`), which call the same helpers the
  CLI tables use.
- **Heavy flows** (`cluster create`, `nodepool create`, `iam create/destroy`,
  `network create/destroy`, deletes, upgrade-policy changes) run the identical
  `osd` binary as a child process with the TUI's effective configuration passed
  as explicit flags (`--project`, `--region`, `--environment`, `--api-endpoint`,
  `--oidc-endpoint`). Output streams live into a blocking, scrollable overlay in
  the TUI (stdout+stderr on one pipe, a buffered scanner, an 80ms UI flush);
  `ctrl+c` cancels the child, `enter`/`esc`/`q` closes when done. Exit codes and
  the child's own output are shown verbatim; the TUI never suspends.
- **IAM edits for custom Roles / RoleBindings** call the same platform API
  Role/RoleBinding clients used by `osd role` / `osd rolebinding`.

## Degraded mode

The TUI uses two distinct platform API endpoints, mirroring the CLI: the
**regional** endpoint (clusters, nodepools, the read-only PlatformRole catalog)
and the **global authorization endpoint** (Roles, RoleBindings). Either can
fail independently and only its own sections degrade; the Overview shows the
combined state, e.g. `authorization API: ok · cluster API: permission denied`.
GCP credentials (ADC) may be unavailable as well; each backend failure
degrades only its own section and IAM-only or network-only sessions keep
working. GCP client construction is lazy and cached.

## Mouse, selection and clipboard

The TUI requests cell-motion mouse reporting, which enables:

- **Clickable sidebar**: left-click a row to select it (expandable rows also
  toggle open/closed), click the panel to focus it. A colored rule on top of
  each pane marks the active one (amber vs faint); Tab switches focus.
  Selection and scrolling
  stay keyboard-consistent (`reclampTreeOffset` keeps the clicked row visible).
- **Draggable divider**: grab the separator between the sidebar and the panel
  with the left button and drag horizontally to resize; the dragged width
  persists for the session and is clamped to the terminal (min 16 cells, the
  panel keeps at least 24). The separator brightens while dragged.
- **Wheel scrolling**: steps the sidebar selection (3 rows) over the sidebar,
  scrolls the detail viewport over the panel, scrolls the exec log in the
  overlay; over the exec log, tail-follow re-arms at the bottom.
- **Copy**: `y` copies the visible detail pane as plain text (ANSI stripped)
  to the system clipboard via OSC 52; in the exec output overlay it copies the
  whole log. Terminals without OSC 52 ignore it (tmux needs
  `set -g set-clipboard on`).
- **Links**: URLs in the pane are registered at render time and underlined
  only while the mouse is over them (the TUI runs in all-motion mode). A
  click on one opens it in the system browser (`xdg-open` / `open` /
  `rundll32 url.dll`); `ctrl+click` copies it verbatim via OSC 52. Works
  regardless of terminal hyperlink support (tmux needs `set -g set-clipboard
  on` for ctrl+click).
- **Arbitrary selection**: hold `shift` while dragging to select text
  natively in the terminal (bypasses the TUI's mouse capture, as in vim/less),
  then your terminal's usual copy applies.
- **Paste**: bracketed paste inserts into form fields and the typed
  confirmation prompt. Elsewhere there is no text input to paste into.

Full in-TUI drag-selection is deliberately not implemented (hit-testing plus
ANSI patching inside the viewport); Shift+drag covers the need with zero
per-line mapping code.

## Nodepool creation form (cluster view)

Pressing `n` on a cluster opens the nodepool form. An async lookup lists, in
the **cluster's own region** (never the TUI context region): the usable zones
whose status is UP (`zones.list`), and the subnets of the cluster-bound VPC in
that region (`subnetworks.list`).

- **Zone**: a dropdown of the discovered zones (same scrolling picker as the
  role/PlatformRole selects), every option a zone in the cluster's region —
  an invalid zone cannot be submitted. It starts on `(none)` until the
  `zones.list` lookup completes; the first zone then becomes the selection.
- **Subnet**: prefilled automatically when the cluster VPC contains exactly one
  subnet in the region; with several, the placeholder lists them (pick-list
  validation); with none, the placeholder says so. `ctrl+y` accepts suggestions.
- No region field is shown — the cluster's region is fixed, and the form lives
  under the cluster. Cross-region nodepool creation is not supported.

Lookup failures degrade gracefully: the zone dropdown degrades to a
free-text input with a note in the form (`zone lookup failed`); validation
falls back to the region-prefix check. The subnet stays free-text with
`ctrl+n`/`ctrl+p` suggestions (`ctrl+y` accepts); with no subnets discovered
the placeholder says so and the pick-list validation disappears.

## View modes (cluster / nodepool)

`v` on a cluster or nodepool cycles the pane between three views:

- **text** (default): the rich summary — spec, status, conditions, nodepools.
- **yaml**: the object as served by the platform API, kubectl-style.
- **json**: the same document as indented JSON.

Long lines are soft-wrapped to the panel width (continuation lines indent past
the current indent); wrapping is display-only. `y` copies the raw, unwrapped
YAML/JSON document — pipe it straight into `yq`, `kubectl apply -f -`, or a
file. `v` cycles `text → yaml → json`.

## Wait popup

Long synchronous remote actions — the initial project load, `R` refresh,
switching project context, verifying the
network, and the preflight engine — run behind a small
wait-wheel popup (`Working…` + the current action). It closes automatically
and the result renders inline. `esc` dismisses the popup; the action keeps
running and its result is still applied when it lands. Background
auto-refresh never opens it.

## Mutability contract (platform API)

The TUI's edit forms offer exactly what the served CRD schemas allow to change:

- **Cluster**: `spec.release.version` (control-plane upgrade), `spec.platform.gcp.endpointAccess`,
  `spec.dns.baseDomain` (only while unset). Identity/network/WIF fields are immutable
  server-side and are rendered read-only. Upgrade policy (`spec.maintenance`) is edited
  through `osd cluster set/clear-upgrade-policy` via subprocess, reusing the CLI's
  argument validation.
- **NodePool**: `spec.nodeCount` (scale), `spec.release.version` (upgrade),
  `spec.platform.gcp.{diskSizeGB, machineType, provisioningModel, onHostMaintenance}`.
  `spec.clusterID`, `spec.platform.gcp.subnet`, `spec.platform.gcp.zone` are immutable
  server-side and are rendered read-only.

Editable fields are limited to what the API accepts; anything else would be
rejected server-side and is therefore not offered.

## Onboarding projects without service-admin

A GCP project is considered onboarded once it has a `service-admin` RoleBinding
(PlatformRole). When the project does **not** have one, the Overview page and
the RoleBindings page show an onboarding block with a clickable link to the
HCP signup page for the selected environment (production:
https://signup.prd.gcp-hcp.devshift.net/, integration:
https://signup.int.gcp-hcp.devshift.net/ — unknown environment labels pass
through like the discovery hostname). Terminals without OSC 8 support show the
URL as plain text.

The block is shown when:

- the binding list loaded and contains no service-admin binding (possibly
  bindings exist for other roles, but no service-admin), or
- the binding list could not be read because the caller has no permissions at
  all (`permission denied`) — the signature of an un-onboarded project (a
  fresh project cannot be read yet, which is why an error there is meaningful).

It is hidden on inconclusive failures (network, 5xx, discovery outages) and
whenever a service-admin binding is present.

## Installations (infra IDs)

The installations list is flattened in the sidebar: one `Infra` root, one
entry per infra ID. When a region is set, only installations whose region
matches (or cannot be determined) are shown in the list, and the content
pane shows two tables — one for the current region, one for the other
regions with a count header. Each installation is a single unit of IAM *and/or*
network infrastructure — the actions on the entry apply to whichever exists:

- `c` on an installation: create a cluster (`osd cluster create`). The TUI
  auto-exports the IAM receipt and network config from the existing
  installation (same converters as `osd iam export` / `osd network export`)
  and invokes the CLI. Export failures abort before the cluster is touched.
- mouse wheel scrolls the pane under the cursor — over the sidebar it steps the
  selection (3 rows), over the panel it scrolls the detail viewport; in the
  exec output popup, the wheel scrolls the log (follow is re-armed at the bottom)
- `pgup` / `pgdn` / `ctrl+u` / `ctrl+d` scroll the focused pane (sidebar moves
  the selection by half a page; content panel scrolls the viewport)

- `a` on a cluster or nodepool page: auto-refresh every 10s. The header shows
  `⟳ 10s` while on. Each tick refreshes only the selected cluster (and its
  nodepools, one namespace List discarded client-side for other clusters) or
  the selected nodepool — roles, IAM discovery and the rest of the UI stay
  untouched. Overlapping ticks are dropped while a refresh is in flight;
  ticks elsewhere in the tree keep the timer but issue no API calls.
- `i` / `n` on the `Infra` section: create an IAM (`osd iam create`, convergent)
  or network (`osd network create`) installation
- on an **installation** page, `i` / `n` create the missing half with the
  **same infra ID** (prefilled in the form): shown only when discovery found
  no IAM (`iam:` sources) / network (`network:` sources) artifacts for that
  infra ID; e.g. after `osd iam create myinfra01`, `n` on that installation
  creates the network for `myinfra01`
- `F` refresh the current view only (`R` refreshes everything): on a cluster
  it reloads the cluster and its nodepools, on a nodepool just that nodepool,
  on a permissions view the Roles/RoleBindings/PlatformRoles, on an
  installation the installation discovery (both artifact tables re-render).
- the IAM and Network sections are always shown (no key) and are derived
  from exactly the refresh dataset 'osd iam list' / 'osd network list' show —
  no extra API calls. Each is a table of the installation's resources:
  - IAM: service accounts (component derived from the email), WIF pools
    (state), custom roles (permission count + stage)
  - Network: network (creation date), subnet (region, CIDR, Private Google
    Access), router and NAT only when egress is configured (NAT shows its
    type and NATed source ranges)
  Regions differing from a set baseline context region are flagged in red;
  nothing is fetched on selection.
- `v` verify — network (direct; subnet↔network + Private Google Access) and,
  when a cluster pins the contract, IAM (`osd iam verify <cluster>`, suspended)
- `I` / `N` destroy IAM / network (typed confirmation; exact `osd iam/network
  destroy --yes` semantics)
- `E` export the IAM receipt (`osd iam export <id> [--version X]`; read-only,
  refuses unless the installation is fully converged — exit 1 with preflight
  findings when not, advising `osd iam create` to converge first) and `W`
  exports the network config JSON read-only from the live resources, in the
  exact formats `osd cluster create --iam-config-file` / `--network-config-file`
  expect.

Discovery itself lives in **`pkg/infra/installations`** (read-only, interface-
friendly `Client` seam) so the CLI and the TUI share one implementation. It
unions, all scoped to the selected project:

1. Cluster `spec.infraID` via the platform API (authoritative for managed clusters).
2. Component service accounts — description stamp `OpenShift Hosted Control Plane
   installation <infra-id> component …` (IAM API).
3. WIF pools — description `Workload Identity Pool for HyperShift cluster <infra-id>`
   (IAM API; soft-deleted pools are ignored).
4. Project custom roles — title/description `HCP <infra-id> role …` /
   `OpenShift Hosted Control Plane installation <infra-id> role …` (IAM API).

The `wifconfigtemplate` package is the IAM *catalog* (contract resolution for
`osd iam create`); it has no project-wide installation listing, which is why
discovery is done directly against GCP. Sources are shown per entry. Probe
failures are listed as warnings on the installations page; sources are shown
per entry.

## Context switching

Project and region are switchable inside the TUI (`p` / `r`): every cached
client and all list data is dropped, endpoints are re-resolved for the new
(project, region) and a full refresh runs. `--environment` (default
`production`, `OSD_ENVIRONMENT` or the config file) is fixed at startup;
regions in the picker come from the environment's discovery manifest — the
same source as `osd regions list`.

## Release channel (non-production)

Every catalog-resolving TUI form (`osd iam create`, `osd iam export`,
`osd cluster create`, cluster-create-from-installation, `osd nodepool
create`, the installation preflight) shows a Channel dropdown on
non-production environments (`OSD_ENVIRONMENT=integration`, …) with the
values `stable`, `fast` and `candidate`. The choice affects only that run;
there is no session-global channel setting. On production the dropdown is
not shown and no `--channel-group` is passed, so the CLI default (`stable`)
applies. Network create takes no channel (no release resolution). The
`--channel-group` flag remains explicitly settable on the CLI in both cases.

## Context switching

Project and region are switchable inside the TUI (`p` / `r`): every cached
client and all list data is dropped, endpoints are re-resolved for the new
(project, region) and a full refresh runs. `--environment` (default
`production`, `OSD_ENVIRONMENT` or the config file) is fixed at startup;
regions in the picker come from the environment's discovery manifest — the
same source as `osd regions list`.

## Release channel (non-production)

On non-production environments (`OSD_ENVIRONMENT=integration`, …) the TUI can
set the release channel for every CLI flow that resolves a release from the
catalog: `osd iam create`, `osd iam export` (hidden `--channel-group`),
`osd cluster create` (hidden `--channel-group`), `osd nodepool create`, and
the installation preflight + cluster-create-from-installation paths (which
export the IAM receipt against that channel internally). Press `C` to pick
`stable` (default), `fast` or `candidate`; the footer shows `C channel:<name>`
when a non-default value is set. The same choice is offered inline in every
catalog-resolving form as a Channel dropdown (prefilled from the session
value; changing it there affects only that run). Network create takes no
channel (no release resolution). The session channel is not persisted: it
starts at `stable`, survives project/region switches, and is never written
back to the config file or the CLI defaults. On production the key is
disabled and everything is fixed to `stable` (the Overview shows
`Channel: stable (fixed on production)`); the `--channel-group` flag remains
explicitly settable on the CLI in both cases.
