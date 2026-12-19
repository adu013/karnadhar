package networking

import (
	"context"
	"fmt"
	"strings"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	awsprovider "github.com/adu013/karnadhar/internal/provider/aws"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

type RouteTableReconciler struct {
	client *ec2.Client
}

func NewRouteTableReconciler(cfg aws.Config) *RouteTableReconciler {
	return &RouteTableReconciler{
		client: ec2.NewFromConfig(cfg),
	}
}

func (r *RouteTableReconciler) Kind() string { return "RouteTable" }

func FindRouteTableByName(ctx context.Context, client *ec2.Client, name string) (*types.RouteTable, error) {
	describeInputRT := &ec2.DescribeRouteTablesInput{
		Filters: awsprovider.NameFilters(name),
	}
	out, err := client.DescribeRouteTables(ctx, describeInputRT)
	if err != nil {
		return nil, err
	}
	if len(out.RouteTables) == 0 {
		return nil, nil
	}
	return &out.RouteTables[0], nil
}

type routeSpec struct {
	DestinationCidrBlock string
	GatewayId            string
}

func parseRoutes(res manifest.ResourceManifest) ([]routeSpec, error) {
	var routes []routeSpec

	// Top-level shorthand (works directly with top-level ResolveRefs)
	topDest := strings.TrimSpace(res.GetString("destinationCidrBlock", ""))
	topGW := strings.TrimSpace(res.GetString("gatewayId", ""))
	if topDest != "" && topGW != "" {
		routes = append(routes, routeSpec{
			DestinationCidrBlock: topDest,
			GatewayId:            topGW,
		})
	}

	// Optional nested routes list
	if raw, ok := res.Spec["routes"]; ok && raw != nil {
		items, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("RouteTable %q: spec.routesmust be a list", res.Name)
		}
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cidr := strings.TrimSpace(fmt.Sprintf("%v", m["destinationCidrBlock"]))
			gw := strings.TrimSpace(fmt.Sprintf("%v", m["gatewayId"]))
			if cidr != "" && gw != "" {
				routes = append(routes, routeSpec{
					DestinationCidrBlock: cidr,
					GatewayId:            gw,
				})
			}
		}
	}
	return routes, nil
}

func parseRTSubnetIDs(res manifest.ResourceManifest) []string {
	var out []string
	if raw, ok := res.Spec["subnetIds"]; ok && raw != nil {
		if items, ok := raw.([]any); ok {
			for _, item := range items {
				if s := strings.TrimSpace(fmt.Sprintf("%v", item)); s != "" {
					out = append(out, s)
				}
			}
		}
	}
	if csv := strings.TrimSpace(res.GetString("subnetIdsCsv", "")); csv != "" {
		for _, part := range strings.Split(csv, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (r *RouteTableReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return engine.Diff{}, fmt.Errorf("RouteTable %q: spec.vpcId is required", res.Name)
	}
	wantRoutes, err := parseRoutes(res)
	if err != nil {
		return engine.Diff{}, err
	}
	wantSubnets := parseRTSubnetIDs(res)

	live, err := FindRouteTableByName(ctx, r.client, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if live == nil {
		return engine.Diff{
			Action: engine.ActionCreate,
			Summary: fmt.Sprintf(
				"Create RouteTable %q (vpc=%s, routes=%d, subnets=%d)",
				res.Name, wantVPC, len(wantRoutes), len(wantSubnets),
			),
		}, nil
	}

	rtID := aws.ToString(live.RouteTableId)

	for _, wr := range wantRoutes {
		if strings.HasPrefix(wr.GatewayId, "${") {
			continue
		}
		matched := false
		for _, lr := range live.Routes {
			if aws.ToString(lr.DestinationCidrBlock) == wr.DestinationCidrBlock && aws.ToString(lr.GatewayId) == wr.GatewayId {
				matched = true
				break
			}
		}
		if !matched {
			return engine.Diff{
				Action:  engine.ActionUpdate,
				Summary: fmt.Sprintf("Update RouteTable %q (%s) routes", res.Name, rtID),
			}, nil
		}
	}

	assocSubnets := make(map[string]bool)
	for _, assoc := range live.Associations {
		if assoc.SubnetId != nil {
			assocSubnets[aws.ToString(assoc.SubnetId)] = true
		}
	}
	for _, sub := range wantSubnets {
		if strings.HasPrefix(sub, "{") {
			continue
		}
		if !assocSubnets[sub] {
			return engine.Diff{
				Action:  engine.ActionUpdate,
				Summary: fmt.Sprintf("Update RouteTable %q (%s) subnet associations", res.Name, rtID),
			}, nil
		}
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("RouteTable %q (%s) is up to date", res.Name, rtID),
	}, nil
}

func (r *RouteTableReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return nil, fmt.Errorf("RouteTable %q: spec.vpcId is required", res.Name)
	}
	wantRoutes, err := parseRoutes(res)
	if err != nil {
		return nil, err
	}
	wantSubnets := parseRTSubnetIDs(res)

	live, err := FindRouteTableByName(ctx, r.client, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		out, err := r.client.CreateRouteTable(ctx, &ec2.CreateRouteTableInput{
			VpcId: aws.String(wantVPC),
			TagSpecifications: []types.TagSpecification{
				{
					ResourceType: types.ResourceTypeRouteTable,
					Tags:         awsprovider.KarnadharTags(res.Name),
				},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create route table %s: %w", res.Name, err)
		}
		live = out.RouteTable
	}

	rtID := aws.ToString(live.RouteTableId)

	existingRoutes := make(map[string]string)
	for _, lr := range live.Routes {
		if lr.DestinationCidrBlock != nil {
			existingRoutes[aws.ToString(lr.DestinationCidrBlock)] = aws.ToString(lr.GatewayId)
		}
	}
	for _, wr := range wantRoutes {
		gotGW, exists := existingRoutes[wr.DestinationCidrBlock]
		if !exists {
			if _, err := r.client.CreateRoute(ctx, &ec2.CreateRouteInput{
				RouteTableId:         live.RouteTableId,
				DestinationCidrBlock: aws.String(wr.DestinationCidrBlock),
				GatewayId:            aws.String(wr.GatewayId),
			}); err != nil {
				return nil, fmt.Errorf("create route %s on %s: %w", wr.DestinationCidrBlock, rtID, err)
			}
		} else if gotGW != wr.GatewayId {
			if _, err := r.client.ReplaceRoute(ctx, &ec2.ReplaceRouteInput{
				RouteTableId:         live.RouteTableId,
				DestinationCidrBlock: aws.String(wr.DestinationCidrBlock),
				GatewayId:            aws.String(wr.GatewayId),
			}); err != nil {
				return nil, fmt.Errorf("replace route %son %s: %w", wr.DestinationCidrBlock, rtID, err)
			}
		}
	}

	assocSubnets := make(map[string]bool)
	for _, assoc := range live.Associations {
		if assoc.SubnetId != nil {
			assocSubnets[aws.ToString(assoc.SubnetId)] = true
		}
	}
	for _, subID := range wantSubnets {
		if !assocSubnets[subID] {
			if _, err := r.client.AssociateRouteTable(ctx, &ec2.AssociateRouteTableInput{
				RouteTableId: live.RouteTableId,
				SubnetId:     aws.String(subID),
			}); err != nil {
				return nil, fmt.Errorf("associate subnet %s with %s: %w", subID, rtID, err)
			}
		}
	}

	return map[string]string{
		"id":    rtID,
		"vpcId": wantVPC,
	}, nil
}

func (r *RouteTableReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := FindRouteTableByName(ctx, r.client, res.Name)
	if err != nil || live == nil {
		return err
	}

	for _, assoc := range live.Associations {
		if !aws.ToBool(assoc.Main) && assoc.RouteTableAssociationId != nil {
			if _, err := r.client.DisassociateRouteTable(ctx, &ec2.DisassociateRouteTableInput{
				AssociationId: assoc.RouteTableAssociationId,
			}); err != nil {
				return fmt.Errorf("disassociate route table: %w", err)
			}
		}
	}

	_, err = r.client.DeleteRouteTable(ctx, &ec2.DeleteRouteTableInput{
		RouteTableId: live.RouteTableId,
	})
	return err
}
