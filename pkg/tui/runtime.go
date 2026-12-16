package tui

import (
	"context"
	"fmt"
	"os"

	"sync"

	tea "charm.land/bubbletea/v2"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/auth"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	gcpiam "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/iam"
	gcpnetwork "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"
)

// runtime carries the resolved configuration and the lazily built API clients.
// A missing or failing client degrades one section instead of aborting the
// session: e.g. IAM-only users can still work with --api-endpoint unset when
// discovery is down for the network section.
type runtime struct {
	cfg         *config.Config
	project     string
	region      string
	environment string

	api        *platformapi.Client // regional platform API: clusters and nodepools
	apiErr     error
	authAPI    *platformapi.Client // global authorization endpoint: roles, bindings, platform roles
	authAPIErr error

	gcp    *gcpiam.Client
	gcpTrg error

	net    *gcpnetwork.Client
	netErr error
	netRegions map[string]netCacheEntry

	regions []string

	// program is the running bubbletea program, set before Run; children
	// streaming output call Send from their goroutines.
	program *tea.Program

	// execCancel cancels the in-flight child process, when one is running.
	execCancel context.CancelFunc

	// execLines buffers the child's output lines between UI flushes; the UI
	// polls it on a ticker instead of one message per line.
	execLines []string

	// mu serialises lazy client construction and context switches.
	mu sync.Mutex
}

// send delivers a message to the program from any goroutine.
func (rt *runtime) send(msg tea.Msg) {
	rt.mu.Lock()
	p := rt.program
	rt.mu.Unlock()
	if p != nil {
		p.Send(msg)
	}
}

// cancelExec kills the in-flight child, if any. Called on ctrl+c in the output overlay.
func (rt *runtime) cancelExec() {
	rt.mu.Lock()
	cancel := rt.execCancel
	rt.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// setContext switches project and region in place, dropping every cached
// client so the next load re-resolves endpoints for the new context. The
// environment is unchanged.
func (rt *runtime) setContext(project, region string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.project = project
	rt.region = region
	rt.cfg.Project = project
	rt.cfg.Region = region
	rt.api = nil
	rt.apiErr = nil
	rt.authAPI = nil
	rt.authAPIErr = nil
	rt.gcp = nil
	rt.gcpTrg = nil
	rt.net = nil
	rt.netErr = nil
}

func newRuntime(ctx context.Context, cfg *config.Config) *runtime {
	rt := &runtime{
		cfg:         cfg,
		project:     cfg.Project,
		region:      cfg.Region,
		environment: cfg.Environment,
	}
	buildAPIClient(ctx, rt)
	return rt
}

// buildAPIClient resolves the regional platform API endpoint (clusters and
// nodepools) and the global authorization endpoint (roles, bindings, platform
// roles) and caches both independently. Each failure degrades only its own
// section; errors are kept for the UI to show.
func buildAPIClient(ctx context.Context, rt *runtime) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	cfg := rt.cfg
	info, err := discovery.NewResolver().Region(ctx, cfg)
	switch {
	case err != nil:
		rt.apiErr = err
	case info.PlatformAPIEndpoint == "":
		rt.apiErr = discovery.EndpointRequiredError(discovery.KindAPI, cfg.Environment)
	default:
		client, err := platformapi.NewClient(info.PlatformAPIEndpoint, cfg.Project, auth.NewTokenSource(auth.PlatformAPIAudience))
		if err != nil {
			rt.apiErr = err
		} else {
			rt.api = client
		}
	}
	authInfo, err := discovery.NewResolver().Authorization(ctx, cfg)
	switch {
	case err != nil:
		rt.authAPIErr = err
	case authInfo.Endpoint == "":
		rt.authAPIErr = discovery.EndpointRequiredError(discovery.KindAuthorization, cfg.Environment)
	default:
		client, err := platformapi.NewClient(authInfo.Endpoint, cfg.Project, auth.NewTokenSource(auth.PlatformAPIAudience))
		if err != nil {
			rt.authAPIErr = err
		} else {
			rt.authAPI = client
		}
	}
}

// apiVersionClient returns the platform API versions client. Reuses the
// cached API client. Returns nil + error if the platform API is unavailable
// (the caller should surface that and refuse the operation).
func (rt *runtime) apiVersionClient(ctx context.Context) (platformapi.VersionInterface, error) {
	rt.mu.Lock()
	client := rt.api
	rt.mu.Unlock()
	if client == nil {
		return nil, fmt.Errorf("platform API unavailable")
	}
	return client.Versions(), nil
}

// apiTemplatesClient returns the platform API WIFConfigTemplate client. Reuses
// the cached API client.
func (rt *runtime) apiTemplatesClient(ctx context.Context) (platformapi.WIFConfigTemplateInterface, error) {
	rt.mu.Lock()
	client := rt.api
	rt.mu.Unlock()
	if client == nil {
		return nil, fmt.Errorf("platform API unavailable")
	}
	return client.WIFConfigTemplates(), nil
}

// authClient returns the cached authorization client (nil when unavailable).
func (rt *runtime) authClient() *platformapi.Client {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.authAPI
}

// requireAuthAPI returns a descriptive error when the authorization endpoint is
// unavailable, instead of dereferencing a nil client.
func (rt *runtime) requireAuthAPI() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.authAPI == nil {
		if rt.authAPIErr != nil {
			return fmt.Errorf("authorization API unavailable: %w", rt.authAPIErr)
		}
		return fmt.Errorf("authorization API unavailable")
	}
	return nil
}

// hasAPI reports whether a usable platform API client exists.
func (rt *runtime) hasAPI() bool { return rt.api != nil }

// gcpClient builds (or returns the cached) GCP IAM client. ADC errors surface
// here so callers render a section-scoped message.
func (rt *runtime) gcpClient(ctx context.Context) (*gcpiam.Client, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.gcp != nil || rt.gcpTrg != nil {
		return rt.gcp, rt.gcpTrg
	}
	client, err := gcpiam.NewClient(ctx, rt.project)
	if err != nil {
		rt.gcpTrg = err
		return nil, err
	}
	rt.gcp = client
	return client, nil
}

// netClient builds (or returns the cached) GCE networking client.
type netCacheEntry struct {
	client *gcpnetwork.Client
	err    error
}

func (rt *runtime) netClient(ctx context.Context) (*gcpnetwork.Client, error) {
	return rt.netClientFor(ctx, rt.region)
}

// netClientFor builds (or returns the cached) GCE networking client for a
// specific region, so installation-scoped network probes work even when the
// TUI's baseline --region is unset. Empty region falls back to the baseline.
func (rt *runtime) netClientFor(ctx context.Context, region string) (*gcpnetwork.Client, error) {
	if region == "" {
		region = rt.region
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if region == rt.region {
		if rt.net != nil || rt.netErr != nil {
			return rt.net, rt.netErr
		}
		client, err := gcpnetwork.NewClient(ctx, rt.project, region)
		if err != nil {
			rt.netErr = err
			return nil, err
		}
		rt.net = client
		return client, nil
	}
	if rt.netRegions == nil {
		rt.netRegions = map[string]netCacheEntry{}
	}
	if entry, ok := rt.netRegions[region]; ok {
		return entry.client, entry.err
	}
	client, err := gcpnetwork.NewClient(ctx, rt.project, region)
	rt.netRegions[region] = netCacheEntry{client: client, err: err}
	return client, err
}

// subprocessArgs re-encodes the effective configuration as explicit flags so a
// child `osd` process sees the same project/region/environment/endpoints as
// the TUI session, regardless of which of them came from flags vs the config
// file.
func (rt *runtime) subprocessArgs(args ...string) []string {
	cfg := rt.cfg
	out := []string{}
	add := func(name, value string) {
		if value != "" {
			out = append(out, fmt.Sprintf("--%s=%s", name, value))
		}
	}
	add("project", cfg.Project)
	add("region", cfg.Region)
	add("environment", cfg.Environment)
	add("api-endpoint", cfg.APIEndpoint)
	add("oidc-endpoint", cfg.OIDCEndpoint)
	return append(out, args...)
}

// osdBinary returns the path to the running osd binary, falling back to PATH lookup.
func osdBinary() string {
	path, err := os.Executable()
	if err != nil || path == "" {
		return "osd"
	}
	return path
}

// pushExecLine appends one child output line to the buffer.
func (rt *runtime) pushExecLine(line string) {
	rt.mu.Lock()
	rt.execLines = append(rt.execLines, line)
	rt.mu.Unlock()
}

// drainExecLines swaps out all buffered lines.
func (rt *runtime) drainExecLines() []string {
	rt.mu.Lock()
	lines := rt.execLines
	rt.execLines = nil
	rt.mu.Unlock()
	return lines
}
