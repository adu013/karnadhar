package networking

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	awsprovider "github.com/adu013/karnadhar/internal/provider/aws"
)

type VPCReconciler struct {
	client *ec2.Client
}

func NewVPCReconciler(cfg aws.Config) *VPCReconciler {
	return &VPCReconciler{
		client: ec2.NewFromConfig(cfg),
	}
}

func (r *VPCReconciler) Kind() string { return "VPC" }

func FindVPCByName(ctx context.Context, client *ec2.Client, name string) (*types.Vpc, error) {
	out, err := client.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{
		Filters: awsprovider.NameFilters(name),
	})
	if err != nil {
		return nil, err
	}
	if len(out.Vpcs) == 0 {
		return nil, nil
	}
	return &out.Vpcs[0], nil
}

func (r *VPCReconciler) isDNSAttrEnabled(ctx context.Context, vpcID string, attr types.VpcAttributeName) (bool, error) {
	out, err := r.client.DescribeVpcAttribute(ctx, &ec2.DescribeVpcAttributeInput{
		VpcId:     aws.String(vpcID),
		Attribute: attr,
	})
	if err != nil {
		return false, err
	}
	if attr == types.VpcAttributeNameEnableDnsHostnames && out.EnableDnsHostnames != nil {
		return aws.ToBool(out.EnableDnsHostnames.Value), nil
	}
	if attr == types.VpcAttributeNameEnableDnsSupport && out.EnableDnsSupport != nil {
		return aws.ToBool(out.EnableDnsSupport.Value), nil
	}
	return false, nil
}

func (r *VPCReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantCIDR := res.GetString("cidrBlock", "10.0.0.0/16")
	wantDNSHostnames := res.GetBool("enableDnsHostnames", true)
	wantDNSSupport := res.GetBool("enableDnsSupport", true)

	live, err := FindVPCByName(ctx, r.client, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if live == nil {
		return engine.Diff{
			Action: engine.ActionCreate,
			Summary: fmt.Sprintf(
				"Create VPC %q (cidr=%s, dnsHostnames=%v, dnsDupport=%v)",
				res.Name, wantCIDR, wantDNSHostnames, wantDNSSupport,
			),
		}, nil
	}

	if aws.ToString(live.CidrBlock) != wantCIDR {
		return engine.Diff{}, fmt.Errorf(
			"VPC %q: cidrBlock is immutable (%s -> %s)",
			res.Name, aws.ToString(live.CidrBlock), wantCIDR,
		)
	}

	vpcID := aws.ToString(live.VpcId)
	gotHostnames, err := r.isDNSAttrEnabled(ctx, vpcID, types.VpcAttributeNameEnableDnsHostnames)
	if err != nil {
		return engine.Diff{}, err
	}
	gotSupport, err := r.isDNSAttrEnabled(ctx, vpcID, types.VpcAttributeNameEnableDnsSupport)
	if err != nil {
		return engine.Diff{}, err
	}

	if gotHostnames != wantDNSHostnames || gotSupport != wantDNSSupport {
		return engine.Diff{
			Action: engine.ActionUpdate,
			Summary: fmt.Sprintf(
				"Update VPC %q (%s) DNS Settings (hostnames: %v -> %v, support: %v -> %v)",
				res.Name, vpcID, gotHostnames, wantDNSHostnames, gotSupport, wantDNSSupport,
			),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("VPC %q (%s) is set up to date", res.Name, vpcID),
	}, nil
}

func (r *VPCReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantCIDR := res.GetString("cidrBlock", "10.0.0.0/16")
	wantDNSHostnames := res.GetBool("enableDnsHostnames", true)
	wantDNSSupport := res.GetBool("enableDnsSupport", true)

	live, err := FindVPCByName(ctx, r.client, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		out, err := r.client.CreateVpc(ctx, &ec2.CreateVpcInput{
			CidrBlock: aws.String(wantCIDR),
			TagSpecifications: []types.TagSpecification{
				{
					ResourceType: types.ResourceTypeVpc,
					Tags:         awsprovider.KarnadharTags(res.Name),
				},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create vpc %s: %w", res.Name, err)
		}
		live = out.Vpc
	} else if aws.ToString(live.CidrBlock) != wantCIDR {
		return nil, fmt.Errorf(
			"VPC %q: cidrBlock is immutable (%s -> %s)",
			res.Name, aws.ToString(live.CidrBlock), wantCIDR,
		)
	}

	if _, err := r.client.ModifyVpcAttribute(ctx, &ec2.ModifyVpcAttributeInput{
		VpcId:            live.VpcId,
		EnableDnsSupport: &types.AttributeBooleanValue{Value: aws.Bool(wantDNSSupport)},
	}); err != nil {
		return nil, fmt.Errorf("modify vps dns support: %w", err)
	}

	if _, err := r.client.ModifyVpcAttribute(ctx, &ec2.ModifyVpcAttributeInput{
		VpcId:              live.VpcId,
		EnableDnsHostnames: &types.AttributeBooleanValue{Value: aws.Bool(wantDNSHostnames)},
	}); err != nil {
		return nil, fmt.Errorf("modify vpc dns hostnames: %w", err)
	}

	vpcID := aws.ToString(live.VpcId)
	return map[string]string{
		"id":   vpcID,
		"cidr": aws.ToString(live.CidrBlock),
	}, nil
}

func (r *VPCReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := FindVPCByName(ctx, r.client, res.Name)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteVpc(ctx, &ec2.DeleteVpcInput{
		VpcId: live.VpcId,
	})
	return err
}

func (r *VPCReconciler) Adopt(ctx context.Context, name, cloudID string) (manifest.ResourceManifest, map[string]string, error) {
	out, err := r.client.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{
		VpcIds: []string{cloudID},
	})
	if err != nil {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("descrive vpc &s: %w", cloudID, err)
	}
	if len(out.Vpcs) == 0 {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("vpc %q not found", cloudID)
	}
	live := out.Vpcs[0]

	dnsHostnames, err := r.isDNSAttrEnabled(ctx, cloudID, types.VpcAttributeNameEnableDnsHostnames)
	if err != nil {
		return manifest.ResourceManifest{}, nil, err
	}

	dnsSupport, err := r.isDNSAttrEnabled(ctx, cloudID, types.VpcAttributeNameEnableDnsSupport)
	if err != nil {
		return manifest.ResourceManifest{}, nil, err
	}

	if _, err := r.client.CreateTags(ctx, &ec2.CreateTagsInput{
		Resources: []string{cloudID},
		Tags:      awsprovider.KarnadharTags(name),
	}); err != nil {
		return manifest.ResourceManifest{}, nil, fmt.Errorf("tag adopted vpc %s: %w", cloudID, err)
	}

	res := manifest.ResourceManifest{
		Kind: "VPC",
		Name: name,
		Spec: map[string]any{
			"cidrBlock":          aws.ToString(live.CidrBlock),
			"enableDnsHostnames": dnsHostnames,
			"enableDnsSupport":   dnsSupport,
		},
	}

	return res, map[string]string{
		"id":   cloudID,
		"cidr": aws.ToString(live.CidrBlock),
	}, nil
}
