package elb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
)

type LoadBalancerReconciler struct {
	client *elasticloadbalancingv2.Client
}

func NewLoadBalancerReconciler(cfg aws.Config) *LoadBalancerReconciler {
	return &LoadBalancerReconciler{
		client: elasticloadbalancingv2.NewFromConfig(cfg),
	}
}

func (r *LoadBalancerReconciler) Kind() string { return "LoadBalancer" }

func getStringSlice(res manifest.ResourceManifest, key string) []string {
	v, ok := res.Spec[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch items := v.(type) {
	case []string:
		out = append(out, items...)
	case []any:
		for _, item := range items {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	sort.Strings(out)
	return out
}

func (r *LoadBalancerReconciler) findLoadBalancer(ctx context.Context, name string) (*types.LoadBalancer, error) {
	out, err := r.client.DescribeLoadBalancers(ctx, &elasticloadbalancingv2.DescribeLoadBalancersInput{
		Names: []string{name},
	})
	if err != nil {
		var notFound *types.LoadBalancerNotFoundException
		if errors.As(err, &notFound) {
			return nil, nil
		}
	}
	if len(out.LoadBalancers) == 0 {
		return nil, nil
	}
	return &out.LoadBalancers[0], nil
}

func (r *LoadBalancerReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	if len(res.Name) > 32 {
		return engine.Diff{}, fmt.Errorf("LoadBalancer %q: AWS ALB name cannot exceed 32 characters (got %d)", res.Name, len(res.Name))
	}

	wantSubnets := getStringSlice(res, "subnets")
	if len(wantSubnets) < 2 {
		return engine.Diff{}, fmt.Errorf("LoadBalancer %q: spec.subnets requires at least 2 subnets across distinct AZs", res.Name)
	}
	wantSGs := getStringSlice(res, "securityGroups")
	wantScheme := strings.TrimSpace(res.GetString("scheme", "internet-facing"))

	live, err := r.findLoadBalancer(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("describe load balancer %s: %w", res.Name, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create LoadBalancer %q (scheme=%s, subnets=%d)", res.Name, wantScheme, len(wantSubnets)),
		}, nil
	}

	if string(live.Scheme) != wantScheme {
		return engine.Diff{}, fmt.Errorf("LoadBalancer %q: scheme is immutable (%s -%s)", res.Name, live.Scheme, wantScheme)
	}

	var liveSubnets []string
	for _, az := range live.AvailabilityZones {
		liveSubnets = append(liveSubnets, aws.ToString(az.SubnetId))
	}
	sort.Strings(liveSubnets)

	liveSGs := append([]string(nil), live.SecurityGroups...)
	sort.Strings(liveSGs)

	albARN := aws.ToString(live.LoadBalancerArn)
	if fmt.Sprint(liveSubnets) != fmt.Sprint(wantSubnets) || fmt.Sprint(liveSGs) != fmt.Sprint(wantSGs) {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update LoadBalancer %q (%s) subnets/securityGroups", res.Name, albARN),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("LoadBalancer %q (%s) is up to date", res.Name, albARN),
	}, nil
}

func (r *LoadBalancerReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	if len(res.Name) > 32 {
		return nil, fmt.Errorf("LoadBalancer %q: AWS ALB name cannot exceed 32 characters (got %d)", res.Name, len(res.Name))
	}

	wantSubnets := getStringSlice(res, "subnets")
	if len(wantSubnets) < 2 {
		return nil, fmt.Errorf("LoadBalancer %q: spec.subnets requires at least 2 subnets across distinct AZs", res.Name)
	}
	wantSGs := getStringSlice(res, "securityGroups")
	wantScheme := strings.TrimSpace(res.GetString("scheme", "internet-facing"))

	live, err := r.findLoadBalancer(ctx, res.Name)
	if err != nil {
		return nil, fmt.Errorf("describe load balancer %s: %w", res.Name, err)
	}

	if live == nil {
		input := &elasticloadbalancingv2.CreateLoadBalancerInput{
			Name:    aws.String(res.Name),
			Type:    types.LoadBalancerTypeEnumApplication,
			Scheme:  types.LoadBalancerSchemeEnum(wantScheme),
			Subnets: wantSubnets,
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		}
		if len(wantSGs) > 0 {
			input.SecurityGroups = wantSGs
		}

		out, err := r.client.CreateLoadBalancer(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("create load balancer %s: %w", res.Name, err)
		}
		if len(out.LoadBalancers) == 0 {
			return nil, fmt.Errorf("create load balancer %s: empty response from AWS", res.Name)
		}
		lb := out.LoadBalancers[0]
		albARN := aws.ToString(lb.LoadBalancerArn)
		return map[string]string{
			"id":                    albARN,
			"arn":                   albARN,
			"dnsName":               aws.ToString(lb.DNSName),
			"canonicalHostedZoneId": aws.ToString(lb.CanonicalHostedZoneId),
		}, nil
	}

	if string(live.Scheme) != wantScheme {
		return nil, fmt.Errorf("LoadBalancer %q: scheme is immutable (%s -> %s)", res.Name, live.Scheme, wantScheme)
	}

	albARN := aws.ToString(live.LoadBalancerArn)

	var liveSubnets []string
	for _, az := range live.AvailabilityZones {
		liveSubnets = append(liveSubnets, aws.ToString(az.SubnetId))
	}
	sort.Strings(liveSubnets)
	if fmt.Sprint(liveSubnets) != fmt.Sprint(wantSubnets) {
		if _, err := r.client.SetSubnets(ctx, &elasticloadbalancingv2.SetSubnetsInput{
			LoadBalancerArn: aws.String(albARN),
			Subnets:         wantSubnets,
		}); err != nil {
			return nil, fmt.Errorf("set subnets on %s: %w", res.Name, err)
		}
	}

	liveSGs := append([]string(nil), live.SecurityGroups...)
	sort.Strings(liveSGs)
	if fmt.Sprint(liveSGs) != fmt.Sprint(wantSGs) {
		if _, err := r.client.SetSecurityGroups(ctx, &elasticloadbalancingv2.SetSecurityGroupsInput{
			LoadBalancerArn: aws.String(albARN),
			SecurityGroups:  wantSGs,
		}); err != nil {
			return nil, fmt.Errorf("set security groups on %s: %w", res.Name, err)
		}
	}

	return map[string]string{
		"id":                  albARN,
		"arn":                 albARN,
		"dnsName":             aws.ToString(live.DNSName),
		"canonicalHostedZone": aws.ToString(live.CanonicalHostedZoneId),
	}, nil
}

func (r *LoadBalancerReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := r.findLoadBalancer(ctx, res.Name)
	if err != nil || live == nil {
		return err
	}
	if _, err = r.client.DeleteLoadBalancer(ctx, &elasticloadbalancingv2.DeleteLoadBalancerInput{
		LoadBalancerArn: live.LoadBalancerArn,
	}); err != nil {
		return err
	}

	// Wait untill AWS finishes releasing AWS ENIs so dependent SecurityGroups/Subnetes can delete cleanly
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
		rem, err := r.findLoadBalancer(ctx, res.Name)
		if err != nil || rem == nil {
			return err
		}
	}
	return fmt.Errorf("timed out waiting for LoadBalancer %q to finish deleting", res.Name)
}
