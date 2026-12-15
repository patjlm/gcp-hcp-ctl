package network

import (
	"context"
	"errors"
	"fmt"
	compute "google.golang.org/api/compute/v1"
	googleapi "google.golang.org/api/googleapi"
)

// networkExportClient is the read-only cloud seam for the network export.
type networkExportClient interface {
	GetNetwork(ctx context.Context, name string) (*compute.Network, error)
	GetSubnet(ctx context.Context, name string) (*compute.Subnetwork, error)
	GetRouter(ctx context.Context, name string) (*compute.Router, error)
}

// ExportNetworkConfig reads the live resources of an existing installation
// and returns the network config JSON in the 'osd network create' output
// format. It refuses to export unless the installation is fully converged:
// network exists, subnet exists in it with Private Google Access, the router
// exists in the given region. The NAT, if present, is reported too.
func ExportNetworkConfig(ctx context.Context, cloud networkExportClient, projectID, region, infraID string) (*CreateOutput, error) {
	networkName, subnetName, routerName, natName := infraID+"-network", infraID+"-subnet", infraID+"-router", infraID+"-nat"

	networkResource, err := cloud.GetNetwork(ctx, networkName)
	if err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("network %s does not exist in project %s; converge first with:\n  osd network create %s --region %s", networkName, projectID, infraID, region)
		}
		return nil, fmt.Errorf("reading network %s: %w\nconverge first with:\n  osd network create %s --region %s", networkName, err, infraID, region)
	}
	subnet, err := cloud.GetSubnet(ctx, subnetName)
	if err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("subnet %s does not exist in region %s; converge first with:\n  osd network create %s --region %s", subnetName, region, infraID, region)
		}
		return nil, fmt.Errorf("reading subnet %s: %w\nconverge first with:\n  osd network create %s --region %s", subnetName, err, infraID, region)
	}
	if err := Verify(ctx, cloud, networkName, subnetName); err != nil {
		return nil, fmt.Errorf("network not converged: %w\nconverge first with:\n  osd network create %s --region %s", err, infraID, region)
	}
	router, err := cloud.GetRouter(ctx, routerName)
	if err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("router %s does not exist in region %s; converge first with:\n  osd network create %s --region %s", routerName, region, infraID, region)
		}
		return nil, fmt.Errorf("reading router %s: %w\nconverge first with:\n  osd network create %s --region %s", routerName, err, infraID, region)
	}
	natFound := ""
	for _, nat := range router.Nats {
		if nat.Name == natName {
			natFound = nat.Name
		}
	}
	return &CreateOutput{
		Region:          region,
		ProjectID:       projectID,
		InfraID:         infraID,
		NetworkName:     networkResource.Name,
		NetworkSelfLink: networkResource.SelfLink,
		SubnetName:      subnet.Name,
		SubnetSelfLink:  subnet.SelfLink,
		SubnetCIDR:      subnet.IpCidrRange,
		RouterName:      router.Name,
		NATName:         natFound,
	}, nil
}

func isNotFound(err error) bool {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code == 404
	}
	return false
}
