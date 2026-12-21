package networking

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	awsprovider "github.com/adu013/karnadhar/internal/provider/aws"
)

type SubnetReconciler struct {
	client *ec2.Client
}

func NewSubnetReconciler(cfg aws.Config) *SubnetReconciler {
	return &SubnetReconciler{
		client: ec2.NewFromConfig(cfg),
	}
}
func (r *SubnetReconciler) Kind() string { return "Subnet" }

func FindSubnetByName(ctx context.Context, client *ec2.Client, name string) (*types.Subnet, error) {
	out, err := client.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{
		Filters: awsprovider.NameFilters(name),
	})
	if err != nil {
		return nil, err
	}
	if len(out.Subnets) == 0 {
		return nil, nil
	}
	return &out.Subnets[0], nil
}

func (r *SubnetReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return engine.Diff{}, fmt.Errorf("Subnet %q: spec.vpcId is required", res.Name)
	}
	wantCIDR := res.GetString("cidrBlock", "")
	wantAZ := res.GetString("availabilityZone", "")
	wantPublicIP := res.GetBool("mapPublicIpOnLaunch", false)

	live, err := FindSubnetByName(ctx, r.client, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if live == nil {
		return engine.Diff{
			Action: engine.ActionCreate,
			Summary: fmt.Sprintf(
				"Create Subnet %q (vpc=%s, cidr=%s, az=%s, publicIP=%v)",
				res.Name, wantVPC, wantCIDR, wantAZ, wantPublicIP,
			),
		}, nil
	}

	if aws.ToString(live.CidrBlock) != wantCIDR {
		return engine.Diff{}, fmt.Errorf(
			"Subnet %q: cidrBlock is immutable (%s -> %s)",
			res.Name, aws.ToString(live.CidrBlock), wantCIDR,
		)
	}

	if !strings.HasPrefix(wantVPC, "${") && aws.ToString(live.VpcId) != wantVPC {
		return engine.Diff{}, fmt.Errorf(
			"Subnet %q: vpcId is immutable (%s -> %s)",
			res.Name, aws.ToString(live.VpcId), wantVPC,
		)
	}

	subnetID := aws.ToString(live.SubnetId)
	gotPublicIP := aws.ToBool(live.MapPublicIpOnLaunch)
	if gotPublicIP != wantPublicIP {
		return engine.Diff{
			Action: engine.ActionUpdate,
			Summary: fmt.Sprintf(
				"Update Subnet %q (%s) mapPublicIpOnLaunch (%v -> %v)",
				res.Name, subnetID, gotPublicIP, wantPublicIP,
			),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("Subnet %q (%s) is up to date", res.Name, subnetID),
	}, nil
}

func (r *SubnetReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return nil, fmt.Errorf("Subnet %q: spec.vpcId is required", res.Name)
	}
	wantCIDR := res.GetString("cidrBlock", "")
	wantAZ := res.GetString("availabilityZone", "")
	wantPublicIP := res.GetBool("mapPublicIpOnLaunch", false)

	live, err := FindSubnetByName(ctx, r.client, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		input := &ec2.CreateSubnetInput{
			VpcId:     aws.String(wantVPC),
			CidrBlock: aws.String(wantCIDR),
			TagSpecifications: []types.TagSpecification{
				{
					ResourceType: types.ResourceTypeSubnet,
					Tags:         awsprovider.KarnadharTags(res.Name),
				},
			},
		}
		if wantAZ != "" {
			input.AvailabilityZone = aws.String(wantAZ)
		}

		out, err := r.client.CreateSubnet(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("create subnet %s: %w", res.Name, err)
		}
		live = out.Subnet
	} else {
		if aws.ToString(live.CidrBlock) != wantCIDR {
			return nil, fmt.Errorf(
				"Subnet %q: cidrBlock is immutable (%s -> %s)",
				res.Name, aws.ToString(live.CidrBlock), wantCIDR,
			)
		}
		if aws.ToString(live.VpcId) != wantVPC {
			return nil, fmt.Errorf(
				"Subnet %q: vpcId is immutable (%s -> %s)",
				res.Name, aws.ToString(live.VpcId), wantVPC,
			)
		}
	}

	if aws.ToBool(live.MapPublicIpOnLaunch) != wantPublicIP {
		if _, err := r.client.ModifySubnetAttribute(ctx, &ec2.ModifySubnetAttributeInput{
			SubnetId:            live.SubnetId,
			MapPublicIpOnLaunch: &types.AttributeBooleanValue{Value: aws.Bool(wantPublicIP)},
		}); err != nil {
			return nil, fmt.Errorf("modify subnet public ip attribute: %w", err)
		}
	}

	subnetID := aws.ToString(live.SubnetId)
	return map[string]string{
		"id":    subnetID,
		"vpcId": aws.ToString(live.VpcId),
		"cidr":  aws.ToString(live.CidrBlock),
	}, nil
}

func (r *SubnetReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := FindSubnetByName(ctx, r.client, res.Name)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteSubnet(ctx, &ec2.DeleteSubnetInput{
		SubnetId: live.SubnetId,
	})
	return err
}

func (r *SubnetReconciler) Adopt(ctx context.Context, name, cloudID string) (manifest.ResourceManifest, map[string]string, error) {
	out, err := r.client.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{
		SubnetIds: []string{cloudID},
	})
	if err != nil {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("describe subnet %s: %w", cloudID, err)
	}
	if len(out.Subnets) == 0 {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("subnet %q not found", cloudID)
	}
	live := out.Subnets[0]

	if _, err := r.client.CreateTags(ctx, &ec2.CreateTagsInput{
		Resources: []string{cloudID},
		Tags:      awsprovider.KarnadharTags(name),
	}); err != nil {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("tag adopted subnet %s: %w", cloudID, err)
	}

	vpcRef := aws.ToString(live.VpcId)
	if vpcOut, err := r.client.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{VpcIds: []string{vpcRef}}); err == nil && len(vpcOut.Vpcs) > 0 {
		for _, t := range vpcOut.Vpcs[0].Tags {
			if aws.ToString(t.Key) == "karnadhar.dev/name" && aws.ToString(t.Value) != "" {
				vpcRef = fmt.Sprintf("${VPC.%s.id}", aws.ToString(t.Value))
				break
			}
		}
	}

	res := manifest.ResourceManifest{
		Kind: "Subnet",
		Name: name,
		Spec: map[string]any{
			"vpcId":               vpcRef,
			"cidrBlock":           aws.ToString(live.CidrBlock),
			"availabilityZone":    aws.ToString(live.AvailabilityZone),
			"mapPublicIpOnLaunch": aws.ToBool(live.MapPublicIpOnLaunch),
		},
	}
	return res, map[string]string{
		"id":   cloudID,
		"cidr": aws.ToString(live.CidrBlock),
	}, nil
}
