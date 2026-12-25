package route53

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"
)

type HostedZoneReconciler struct {
	client *route53.Client
}

func NewHostedZoneReconciler(cfg aws.Config) *HostedZoneReconciler {
	return &HostedZoneReconciler{
		client: route53.NewFromConfig(cfg),
	}
}

func (r *HostedZoneReconciler) Kind() string { return "Route53HostedZone" }

func (r *HostedZoneReconciler) findZoneByName(ctx context.Context, domainName string, private bool) (*types.HostedZone, error) {
	want := normalizeDNSName(domainName) + "."
	out, err := r.client.ListHostedZonesByName(ctx, &route53.ListHostedZonesByNameInput{
		DNSName:  aws.String(want),
		MaxItems: aws.Int32(10),
	})
	if err != nil {
		return nil, err
	}

	for i := range out.HostedZones {
		hz := &out.HostedZones[i]
		isPrivate := hz.Config != nil && hz.Config.PrivateZone
		if aws.ToString(hz.Name) == want && isPrivate == private {
			return hz, nil
		}
	}
	return nil, nil
}

func (r *HostedZoneReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	domain := normalizeDNSName(res.GetString("domainName", res.Name))
	if domain == "" {
		return engine.Diff{}, fmt.Errorf("Route53HostedZone %q: spec.domainName is required", res.Name)
	}
	vpcID := strings.TrimSpace(res.GetString("vpcId", ""))
	isPrivate := vpcID != "" || res.GetBool("private", false)
	if isPrivate && vpcID == "" {
		return engine.Diff{}, fmt.Errorf("Route53HostedZone %q: spec.vpcId is required for private hosted zones", res.Name)
	}
	wantComment := res.GetString("comment", fmt.Sprintf("Managed by Karnadhar (%s)", res.Name))
	live, err := r.findZoneByName(ctx, domain, isPrivate)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("list hosted zones for %s: %w", domain, err)
	}
	if live == nil {
		zoneType := "public"
		if isPrivate {
			zoneType = "private"
		}
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create Route53HostedZone %q (%s %s)", res.Name, domain, zoneType),
		}, nil
	}

	zoneID := normalizeZoneID(aws.ToString(live.Id))
	liveComment := ""
	if live.Config != nil {
		liveComment = aws.ToString(live.Config.Comment)
	}
	if liveComment != wantComment {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update Route53HostedZone %q (%s) comment", res.Name, zoneID),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("Route53HostedZone %q (%s) is up to date", res.Name, zoneID),
	}, nil
}

func (r *HostedZoneReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	domain := normalizeDNSName(res.GetString("domainName", res.Name))
	if domain == "" {
		return nil, fmt.Errorf("Route53HostedZone %q: spec.domainName is required", res.Name)
	}
	vpcID := strings.TrimSpace(res.GetString("vpcId", ""))
	vpcRegion := strings.TrimSpace(res.GetString("vpcRegion", r.client.Options().Region))
	isPrivate := vpcID != "" || res.GetBool("private", false)
	if isPrivate && vpcID == "" {
		return nil, fmt.Errorf("Route53HostedZone %q: spec.vpcId is required for private hosted zones", res.Name)
	}
	wantComment := res.GetString("comment", fmt.Sprintf("Managed by Karnadhar (%s)", res.Name))

	live, err := r.findZoneByName(ctx, domain, isPrivate)
	if err != nil {
		return nil, fmt.Errorf("list hosted zones for %s: %w", domain, err)
	}

	var zoneID string
	var nameServers []string

	if live == nil {
		input := &route53.CreateHostedZoneInput{
			Name:            aws.String(domain + "."),
			CallerReference: aws.String(fmt.Sprintf("kd-%s-%d", res.Name, time.Now().UnixNano())),
			HostedZoneConfig: &types.HostedZoneConfig{
				Comment:     aws.String(wantComment),
				PrivateZone: isPrivate,
			},
		}
		if isPrivate {
			input.VPC = &types.VPC{
				VPCId:     aws.String(vpcID),
				VPCRegion: types.VPCRegion(vpcRegion),
			}
		}

		out, err := r.client.CreateHostedZone(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("create hosted zone %s: %w", domain, err)
		}
		zoneID = normalizeZoneID(aws.ToString(out.HostedZone.Id))
		if out.DelegationSet != nil {
			nameServers = out.DelegationSet.NameServers
		}

		_, _ = r.client.ChangeTagsForResource(ctx, &route53.ChangeTagsForResourceInput{
			ResourceType: types.TagResourceTypeHostedzone,
			ResourceId:   aws.String(zoneID),
			AddTags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		})
	} else {
		zoneID = normalizeZoneID(aws.ToString(live.Id))
		liveComment := ""
		if live.Config != nil {
			liveComment = aws.ToString(live.Config.Comment)
		}
		if liveComment != wantComment {
			if _, err := r.client.UpdateHostedZoneComment(ctx, &route53.UpdateHostedZoneCommentInput{
				Id:      aws.String(zoneID),
				Comment: aws.String(wantComment),
			}); err != nil {
				return nil, fmt.Errorf("update hosted zone comment %s: %w", zoneID, err)
			}
		}
		hzOut, err := r.client.GetHostedZone(ctx, &route53.GetHostedZoneInput{
			Id: aws.String(zoneID),
		})
		if err == nil && hzOut.DelegationSet != nil {
			nameServers = hzOut.DelegationSet.NameServers
		}
	}

	return map[string]string{
		"id":          zoneID,
		"zoneId":      zoneID,
		"domainName":  domain,
		"nameServers": strings.Join(nameServers, ","),
	}, nil
}

func (r *HostedZoneReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	domain := normalizeDNSName(res.GetString("domainName", res.Name))
	if domain == "" {
		return nil
	}
	vpcID := strings.TrimSpace(res.GetString("vpcId", ""))
	isPrivate := vpcID != "" || res.GetBool("private", false)
	live, err := r.findZoneByName(ctx, domain, isPrivate)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteHostedZone(ctx, &route53.DeleteHostedZoneInput{
		Id: aws.String(normalizeZoneID(aws.ToString(live.Id))),
	})
	return err
}
