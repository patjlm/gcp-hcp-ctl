// Package networking provides a client for managing GCP network resources
// including VPC networks, subnets, and routers (including NAT configuration).
package networking

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/apierror"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const (
	operationTimeout      = 5 * time.Minute
	operationPollInterval = 2 * time.Second
)

func wrapAuthError(action string, err error) error {
	if apierror.From(err) != nil {
		return apierror.Wrap(action, err)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "could not find default credentials"):
		return fmt.Errorf("%s: no GCP credentials found\n\n"+
			"    gcloud auth application-default login\n"+
			"  Or set GOOGLE_APPLICATION_CREDENTIALS to a service account key file: %w", action, err)
	case strings.Contains(msg, "token expired") || strings.Contains(msg, "oauth2: token expired"):
		return fmt.Errorf("%s: GCP credentials have expired\n\n"+
			"    gcloud auth application-default login: %w", action, err)
	case isPermissionDeniedError(err):
		return fmt.Errorf("%s: permission denied\n\n"+
			"  Ensure the Compute Engine API is enabled:\n\n    gcloud services enable compute.googleapis.com --project <project>: %w", action, err)
	default:
		return fmt.Errorf("%s: %w", action, err)
	}
}

func isPermissionDeniedError(err error) bool {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == 403 {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "PermissionDenied") || strings.Contains(msg, "permission denied")
}

// Client wraps the GCP Compute Engine API for network operations.
type Client struct {
	projectID string
	region    string
	service   *compute.Service
}

// NewClient creates a new networking client using Application Default Credentials.
func NewClient(ctx context.Context, projectID, region string, opts ...option.ClientOption) (*Client, error) {
	if projectID == "" {
		return nil, fmt.Errorf("projectID is required")
	}
	if region == "" {
		return nil, fmt.Errorf("region is required")
	}
	client, err := NewProjectClient(ctx, projectID, opts...)
	if err != nil {
		return nil, err
	}
	client.region = region
	return client, nil
}

// NewProjectClient supports project-scoped reads without selecting a region.
func NewProjectClient(ctx context.Context, projectID string, opts ...option.ClientOption) (*Client, error) {
	if projectID == "" {
		return nil, fmt.Errorf("projectID is required")
	}

	opts = append(opts, option.WithScopes(compute.CloudPlatformScope))
	service, err := compute.NewService(ctx, opts...)
	if err != nil {
		return nil, wrapAuthError("creating networking client", err)
	}
	return &Client{
		projectID: projectID,
		service:   service,
	}, nil
}

// ListZones lists the zone names in the given region whose status is UP.
func (c *Client) ListZones(ctx context.Context, region string) ([]string, error) {
	suffix := "/regions/" + region
	var zones []string
	pageToken := ""
	for {
		req := c.service.Zones.List(c.projectID)
		if pageToken != "" {
			req = req.PageToken(pageToken)
		}
		page, err := req.Context(ctx).Do()
		if err != nil {
			return nil, wrapAuthError("listing zones", err)
		}
		for _, z := range page.Items {
			if strings.HasSuffix(z.Region, suffix) && strings.EqualFold(z.Status, "UP") {
				zones = append(zones, z.Name)
			}
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	sort.Strings(zones)
	return zones, nil
}

// ListNetworks lists every VPC network in the project.
func (c *Client) ListNetworks(ctx context.Context) ([]*compute.Network, error) {
	var networks []*compute.Network
	pageToken := ""
	for {
		req := c.service.Networks.List(c.projectID)
		if pageToken != "" {
			req = req.PageToken(pageToken)
		}
		page, err := req.Context(ctx).Do()
		if err != nil {
			return nil, wrapAuthError("listing networks", err)
		}
		networks = append(networks, page.Items...)
		if page.NextPageToken == "" {
			return networks, nil
		}
		pageToken = page.NextPageToken
	}
}

// AggregatedSubnets lists subnets across every region in the project. The
// map key is the bare region (e.g. us-central1). Useful for installation
// discovery that should not require an explicit region.
func (c *Client) AggregatedSubnets(ctx context.Context) (map[string][]*compute.Subnetwork, error) {
	out := map[string][]*compute.Subnetwork{}
	pageToken := ""
	for {
		req := c.service.Subnetworks.AggregatedList(c.projectID).MaxResults(500)
		if pageToken != "" {
			req = req.PageToken(pageToken)
		}
		page, err := req.Context(ctx).Do()
		if err != nil {
			return nil, wrapAuthError("listing aggregated subnets", err)
		}
		for scope, scoped := range page.Items {
			prefix := "regions/"
			if !strings.HasPrefix(scope, prefix) {
				continue
			}
			region := strings.TrimPrefix(scope, prefix)
			rest := scoped.Subnetworks
			out[region] = append(out[region], rest...)
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		pageToken = page.NextPageToken
	}
}

// AggregatedRouters lists routers across every region in the project. The
// map key is the bare region (e.g. us-central1).
func (c *Client) AggregatedRouters(ctx context.Context) (map[string][]*compute.Router, error) {
	out := map[string][]*compute.Router{}
	pageToken := ""
	for {
		req := c.service.Routers.AggregatedList(c.projectID).MaxResults(500)
		if pageToken != "" {
			req = req.PageToken(pageToken)
		}
		page, err := req.Context(ctx).Do()
		if err != nil {
			return nil, wrapAuthError("listing aggregated routers", err)
		}
		for scope, scoped := range page.Items {
			prefix := "regions/"
			if !strings.HasPrefix(scope, prefix) {
				continue
			}
			region := strings.TrimPrefix(scope, prefix)
			out[region] = append(out[region], scoped.Routers...)
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		pageToken = page.NextPageToken
	}
}

// ListSubnets lists every subnet in the client's region.
func (c *Client) ListSubnets(ctx context.Context) ([]*compute.Subnetwork, error) {
	if c.region == "" {
		return nil, fmt.Errorf("region is required to list subnets")
	}
	var subnets []*compute.Subnetwork
	pageToken := ""
	for {
		req := c.service.Subnetworks.List(c.projectID, c.region)
		if pageToken != "" {
			req = req.PageToken(pageToken)
		}
		page, err := req.Context(ctx).Do()
		if err != nil {
			return nil, wrapAuthError("listing subnets", err)
		}
		subnets = append(subnets, page.Items...)
		if page.NextPageToken == "" {
			return subnets, nil
		}
		pageToken = page.NextPageToken
	}
}

// ListRouters lists every Cloud Router in the client's region.
func (c *Client) ListRouters(ctx context.Context) ([]*compute.Router, error) {
	if c.region == "" {
		return nil, fmt.Errorf("region is required to list routers")
	}
	var routers []*compute.Router
	pageToken := ""
	for {
		req := c.service.Routers.List(c.projectID, c.region)
		if pageToken != "" {
			req = req.PageToken(pageToken)
		}
		page, err := req.Context(ctx).Do()
		if err != nil {
			return nil, wrapAuthError("listing routers", err)
		}
		routers = append(routers, page.Items...)
		if page.NextPageToken == "" {
			return routers, nil
		}
		pageToken = page.NextPageToken
	}
}

func (c *Client) GetRegionalQuotas(ctx context.Context, region string) ([]*compute.Quota, error) {
	result, err := c.service.Regions.Get(c.projectID, region).Fields("quotas").Context(ctx).Do()
	if err != nil {
		return nil, wrapAuthError("reading regional Compute quotas", err)
	}
	return result.Quotas, nil
}

func (c *Client) GetProjectQuotas(ctx context.Context) ([]*compute.Quota, error) {
	result, err := c.service.Projects.Get(c.projectID).Fields("quotas").Context(ctx).Do()
	if err != nil {
		return nil, wrapAuthError("reading project Compute quotas", err)
	}
	return result.Quotas, nil
}

// ============================================================================
// VPC Networks
// ============================================================================

func (c *Client) InsertNetwork(ctx context.Context, network *compute.Network) error {
	op, err := c.service.Networks.Insert(c.projectID, network).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("inserting network", err)
	}
	return c.waitGlobalOperation(ctx, op.Name)
}

func (c *Client) GetNetwork(ctx context.Context, name string) (*compute.Network, error) {
	net, err := c.service.Networks.Get(c.projectID, name).Context(ctx).Do()
	if err != nil {
		return nil, wrapAuthError("getting network", err)
	}
	return net, nil
}

func (c *Client) DeleteNetwork(ctx context.Context, name string) error {
	op, err := c.service.Networks.Delete(c.projectID, name).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("deleting network", err)
	}
	return c.waitGlobalOperation(ctx, op.Name)
}

// ============================================================================
// Subnets
// ============================================================================

func (c *Client) InsertSubnet(ctx context.Context, subnet *compute.Subnetwork) error {
	op, err := c.service.Subnetworks.Insert(c.projectID, c.region, subnet).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("inserting subnet", err)
	}
	return c.waitRegionOperation(ctx, op.Name)
}

func (c *Client) GetSubnet(ctx context.Context, name string) (*compute.Subnetwork, error) {
	sub, err := c.service.Subnetworks.Get(c.projectID, c.region, name).Context(ctx).Do()
	if err != nil {
		return nil, wrapAuthError("getting subnet", err)
	}
	return sub, nil
}

func (c *Client) DeleteSubnet(ctx context.Context, name string) error {
	op, err := c.service.Subnetworks.Delete(c.projectID, c.region, name).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("deleting subnet", err)
	}
	return c.waitRegionOperation(ctx, op.Name)
}

// ============================================================================
// Routers
// ============================================================================

func (c *Client) InsertRouter(ctx context.Context, router *compute.Router) error {
	op, err := c.service.Routers.Insert(c.projectID, c.region, router).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("inserting router", err)
	}
	return c.waitRegionOperation(ctx, op.Name)
}

func (c *Client) GetRouter(ctx context.Context, name string) (*compute.Router, error) {
	r, err := c.service.Routers.Get(c.projectID, c.region, name).Context(ctx).Do()
	if err != nil {
		return nil, wrapAuthError("getting router", err)
	}
	return r, nil
}

func (c *Client) PatchRouter(ctx context.Context, name string, router *compute.Router) error {
	op, err := c.service.Routers.Patch(c.projectID, c.region, name, router).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("patching router", err)
	}
	return c.waitRegionOperation(ctx, op.Name)
}

func (c *Client) DeleteRouter(ctx context.Context, name string) error {
	op, err := c.service.Routers.Delete(c.projectID, c.region, name).Context(ctx).Do()
	if err != nil {
		return wrapAuthError("deleting router", err)
	}
	return c.waitRegionOperation(ctx, op.Name)
}

// ============================================================================
// Operations
// ============================================================================

func (c *Client) waitGlobalOperation(ctx context.Context, opName string) error {
	waitCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	for {
		op, err := c.service.GlobalOperations.Wait(c.projectID, opName).Context(waitCtx).Do()
		if err != nil {
			return fmt.Errorf("waiting for operation: %w", err)
		}
		if op.Status == "DONE" {
			if op.Error != nil {
				return fmt.Errorf("operation failed: %s", formatOperationErrors(op.Error.Errors))
			}
			return nil
		}
		select {
		case <-time.After(operationPollInterval):
		case <-waitCtx.Done():
			return fmt.Errorf("operation canceled during polling: %w", waitCtx.Err())
		}
	}
}

func (c *Client) waitRegionOperation(ctx context.Context, opName string) error {
	waitCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	for {
		op, err := c.service.RegionOperations.Wait(c.projectID, c.region, opName).Context(waitCtx).Do()
		if err != nil {
			return fmt.Errorf("waiting for operation: %w", err)
		}
		if op.Status == "DONE" {
			if op.Error != nil {
				return fmt.Errorf("operation failed: %s", formatOperationErrors(op.Error.Errors))
			}
			return nil
		}
		select {
		case <-time.After(operationPollInterval):
		case <-waitCtx.Done():
			return fmt.Errorf("operation canceled during polling: %w", waitCtx.Err())
		}
	}
}

func formatOperationErrors(errors []*compute.OperationErrorErrors) string {
	if len(errors) == 0 {
		return "unknown error"
	}
	var messages []string
	for _, e := range errors {
		messages = append(messages, fmt.Sprintf("%s: %s", e.Code, e.Message))
	}
	return strings.Join(messages, "; ")
}
