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

type InternetGatewayReconciler struct {
	client *ec2.Client
}

func NewInternetGatewayReconciler(cfg aws.Config) *InternetGatewayReconciler {
	return &InternetGatewayReconciler{
		client: ec2.NewFromConfig(cfg),
	}
}

func (r *InternetGatewayReconciler) Kind() string { return "InternetGateway" }

func FindIGByName(ctx context.Context, client *ec2.Client, name string) (*types.InternetGateway, error) {
	out, err := client.DescribeInternetGateways(ctx, &ec2.DescribeInternetGatewaysInput{
		Filters: awsprovider.NameFilters(name),
	})
	if err != nil {
		return nil, err
	}
	if len(out.InternetGateways) == 0 {
		return nil, nil
	}
	return &out.InternetGateways[0], nil
}

func (r *InternetGatewayReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantVpc := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVpc == "" {
		return engine.Diff{}, fmt.Errorf("InternetGateway %q: spec.vpcId is required", res.Name)
	}

	live, err := FindIGByName(ctx, r.client, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create InternetGateway %q (vpc=%s)", res.Name, wantVpc),
		}, nil
	}

	igwID := aws.ToString(live.InternetGatewayId)
	attachedVPC := ""
	if len(live.Attachments) > 0 {
		attachedVPC = aws.ToString(live.Attachments[0].VpcId)
	}

	if !strings.HasPrefix(wantVpc, "${") && attachedVPC != wantVpc {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("AttachInternetGateway %q (%s) to VPC %s", res.Name, igwID, wantVpc),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("InternetGateway %q (%s) is up to date", res.Name, igwID),
	}, nil
}

func (r *InternetGatewayReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return nil, fmt.Errorf("InternetGateway %q: spec.vpcId is required", res.Name)
	}

	live, err := FindIGByName(ctx, r.client, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		out, err := r.client.CreateInternetGateway(ctx, &ec2.CreateInternetGatewayInput{
			TagSpecifications: []types.TagSpecification{
				{
					ResourceType: types.ResourceTypeInternetGateway,
					Tags:         awsprovider.KarnadharTags(res.Name),
				},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create internet gateway %s: %w", res.Name, err)
		}
		live = out.InternetGateway
	}

	igwId := aws.ToString(live.InternetGatewayId)
	alreadyAttached := false
	for _, att := range live.Attachments {
		detachInputIG := &ec2.DetachInternetGatewayInput{
			InternetGatewayId: live.InternetGatewayId,
			VpcId:             att.VpcId,
		}
		if aws.ToString(att.VpcId) == wantVPC {
			alreadyAttached = true
		} else if att.VpcId != nil {
			if _, err := r.client.DetachInternetGateway(ctx, detachInputIG); err != nil {
				return nil, fmt.Errorf("detach internet gateway %s: %w", igwId, err)
			}
		}
	}

	if !alreadyAttached {
		attachInputIG := &ec2.AttachInternetGatewayInput{
			InternetGatewayId: live.InternetGatewayId,
			VpcId:             aws.String(wantVPC),
		}
		if _, err := r.client.AttachInternetGateway(ctx, attachInputIG); err != nil {
			return nil, fmt.Errorf("attach input gateway %s to %s: %w", igwId, wantVPC, err)
		}
	}

	return map[string]string{
		"id":    igwId,
		"vpcId": wantVPC,
	}, nil
}

func (r *InternetGatewayReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := FindIGByName(ctx, r.client, res.Name)
	if err != nil || live == nil {
		return err
	}

	for _, att := range live.Attachments {
		detachInputIG := &ec2.DetachInternetGatewayInput{
			InternetGatewayId: live.InternetGatewayId,
			VpcId:             att.VpcId,
		}
		if att.VpcId != nil {
			if _, err := r.client.DetachInternetGateway(ctx, detachInputIG); err != nil {
				return fmt.Errorf("detach internet gateway %s: %w", aws.ToString(live.InternetGatewayId), err)
			}
		}
	}

	deleteInputIG := &ec2.DeleteInternetGatewayInput{
		InternetGatewayId: live.InternetGatewayId,
	}
	_, err = r.client.DeleteInternetGateway(ctx, deleteInputIG)
	return err
}
