package elb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
)

type TargetGroupReconciler struct {
	client *elasticloadbalancingv2.Client
}

func NewTargetGroupReconciler(cfg aws.Config) *TargetGroupReconciler {
	return &TargetGroupReconciler{
		client: elasticloadbalancingv2.NewFromConfig(cfg),
	}
}

func (r *TargetGroupReconciler) Kind() string { return "TargetGroup" }

func (r *TargetGroupReconciler) findTargetGroup(ctx context.Context, name string) (*types.TargetGroup, error) {
	out, err := r.client.DescribeTargetGroups(ctx, &elasticloadbalancingv2.DescribeTargetGroupsInput{
		Names: []string{name},
	})
	if err != nil {
		var notFound *types.TargetGroupNotFoundException
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, nil
	}
	if len(out.TargetGroups) == 0 {
		return nil, nil
	}
	return &out.TargetGroups[0], nil
}

func (r *TargetGroupReconciler) liveTargets(ctx context.Context, tgARN string) ([]string, error) {
	out, err := r.client.DescribeTargetHealth(ctx, &elasticloadbalancingv2.DescribeTargetHealthInput{
		TargetGroupArn: aws.String(tgARN),
	})
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range out.TargetHealthDescriptions {
		if d.Target != nil && d.Target.Id != nil {
			ids = append(ids, aws.ToString(d.Target.Id))
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (r *TargetGroupReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	if len(res.Name) > 32 {
		return engine.Diff{}, fmt.Errorf("TargetGroup %q: AWS name cannot exceed 32 characters (got %d)", res.Name, len(res.Name))
	}

	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return engine.Diff{}, fmt.Errorf("TargetGroup %q: spec.vpcId is required", res.Name)
	}
	wantPort := int32(res.GetInt("port", 80))
	wantProto := strings.ToUpper(strings.TrimSpace(res.GetString("protocol", "HTTP")))
	wantType := strings.ToLower(strings.TrimSpace(res.GetString("targetType", "instance")))
	wantHCPath := strings.TrimSpace(res.GetString("healthCheckPath", "/"))
	wantHCProto := strings.ToUpper(strings.TrimSpace(res.GetString("healthCheckProtocol", wantProto)))
	wantMatcher := strings.TrimSpace(res.GetString("matcherHttpCode", "200"))

	_, hasTargets := res.Spec["targets"]
	wantTargets := getStringSlice(res, "targets")

	live, err := r.findTargetGroup(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("describe target group %s: %w", res.Name, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create TargetGroup %q (%s:%d, type=%s)", res.Name, wantProto, wantPort, wantType),
		}, nil
	}

	if !strings.HasPrefix(wantVPC, "${") && aws.ToString(live.VpcId) != wantVPC {
		return engine.Diff{}, fmt.Errorf("TargetGroup %q: vpcId is immutable (%s -> %s)", res.Name, aws.ToString(live.VpcId), wantVPC)
	}
	if aws.ToInt32(live.Port) != wantPort {
		return engine.Diff{}, fmt.Errorf("TargetGroup %q: port is immutable (%d -> %d)", res.Name, aws.ToInt32(live.Port), wantPort)
	}
	if string(live.Protocol) != wantProto {
		return engine.Diff{}, fmt.Errorf("TargetGroup %q: protocol is immutable (%s -> %s)", res.Name, live.Protocol, wantProto)
	}
	if string(live.TargetType) != wantType {
		return engine.Diff{}, fmt.Errorf("TargetGroup %q: targetType is immutable (%s -> %s)", res.Name, live.TargetType, wantType)
	}

	tgARN := aws.ToString(live.TargetGroupArn)
	liveMatcher := "200"
	if live.Matcher != nil && live.Matcher.HttpCode != nil {
		liveMatcher = aws.ToString(live.Matcher.HttpCode)
	}

	drifted := aws.ToString(live.HealthCheckPath) != wantHCPath ||
		string(live.HealthCheckProtocol) != wantHCProto ||
		liveMatcher != wantMatcher

	if !drifted && hasTargets {
		liveIDs, err := r.liveTargets(ctx, tgARN)
		if err != nil {
			return engine.Diff{}, fmt.Errorf("describe target health %s: %w", res.Name, err)
		}
		if fmt.Sprint(liveIDs) != fmt.Sprint(wantTargets) {
			drifted = true
		}
	}

	if drifted {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update TargetGroup %q (%s) healthCheck/targets", res.Name, tgARN),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("TargetGroup %q (%s) is up to date", res.Name, tgARN),
	}, nil
}

func (r *TargetGroupReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	if len(res.Name) > 32 {
		return nil, fmt.Errorf("TargetGroup %q: AWS name cannot exceed 32 characters (got %d)", res.Name, len(res.Name))
	}

	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return nil, fmt.Errorf("TargetGroup %q: spec.vpcId is required", res.Name)
	}
	wantPort := int32(res.GetInt("port", 80))
	wantProto := strings.ToUpper(strings.TrimSpace(res.GetString("protocol", "HTTP")))
	wantType := strings.ToLower(strings.TrimSpace(res.GetString("targetType", "instance")))
	wantHCPath := strings.TrimSpace(res.GetString("healthCheckPath", "/"))
	wantHCProto := strings.ToUpper(strings.TrimSpace(res.GetString("healthCheckProtocol", wantProto)))
	wantMatcher := strings.TrimSpace(res.GetString("matcherHttpCode", "200"))

	_, hasTargets := res.Spec["targets"]
	wantTargets := getStringSlice(res, "targets")

	live, err := r.findTargetGroup(ctx, res.Name)
	if err != nil {
		return nil, fmt.Errorf("describe target group %s: %w", res.Name, err)
	}

	var tgARN string
	if live == nil {
		out, err := r.client.CreateTargetGroup(ctx, &elasticloadbalancingv2.CreateTargetGroupInput{
			Name:                aws.String(res.Name),
			VpcId:               aws.String(wantVPC),
			Port:                aws.Int32(wantPort),
			Protocol:            types.ProtocolEnum(wantProto),
			TargetType:          types.TargetTypeEnum(wantType),
			HealthCheckPath:     aws.String(wantHCPath),
			HealthCheckProtocol: types.ProtocolEnum(wantHCProto),
			Matcher:             &types.Matcher{HttpCode: aws.String(wantMatcher)},
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create target group %s: %w", res.Name, err)
		}
		if len(out.TargetGroups) == 0 {
			return nil, fmt.Errorf("create target group %s: empty response from AWS", res.Name)
		}
		tgARN = aws.ToString(out.TargetGroups[0].TargetGroupArn)
	} else {
		if aws.ToString(live.VpcId) != wantVPC {
			return nil, fmt.Errorf("TargetGroup %q: vpcId is immutable (%s -> %s)", res.Name, aws.ToString(live.VpcId), wantVPC)
		}
		if aws.ToInt32(live.Port) != wantPort {
			return nil, fmt.Errorf("TargetGroup %q: port is immutable (%d -> %d)", res.Name, aws.ToInt32(live.Port), wantPort)
		}
		if string(live.Protocol) != wantProto {
			return nil, fmt.Errorf("TargetGroup %q: protocol is immutable (%s -> %s)", res.Name, live.Protocol, wantProto)
		}
		if string(live.TargetType) != wantType {
			return nil, fmt.Errorf("TargetGroup %q: targetType is immutable (%s -> %s)", res.Name, live.TargetType, wantType)
		}

		tgARN = aws.ToString(live.TargetGroupArn)
		if _, err := r.client.ModifyTargetGroup(ctx, &elasticloadbalancingv2.ModifyTargetGroupInput{
			TargetGroupArn:      aws.String(tgARN),
			HealthCheckPath:     aws.String(wantHCPath),
			HealthCheckProtocol: types.ProtocolEnum(wantHCProto),
			Matcher:             &types.Matcher{HttpCode: aws.String(wantMatcher)},
		}); err != nil {
			return nil, fmt.Errorf("modify target group %s: %w", res.Name, err)
		}
	}

	if hasTargets {
		liveIDs, err := r.liveTargets(ctx, tgARN)
		if err != nil {
			return nil, fmt.Errorf("describe target health %s: %w", res.Name, err)
		}

		wantSet := make(map[string]bool, len(wantTargets))
		for _, id := range wantTargets {
			wantSet[id] = true
		}
		liveSet := make(map[string]bool, len(liveIDs))
		for _, id := range liveIDs {
			liveSet[id] = true
		}

		var toDeregister []types.TargetDescription
		for _, id := range liveIDs {
			if !wantSet[id] {
				toDeregister = append(toDeregister, types.TargetDescription{Id: aws.String(id)})
			}
		}
		if len(toDeregister) > 0 {
			if _, err := r.client.DeregisterTargets(ctx, &elasticloadbalancingv2.DeregisterTargetsInput{
				TargetGroupArn: aws.String(tgARN),
				Targets:        toDeregister,
			}); err != nil {
				return nil, fmt.Errorf("deregister targets on %s: %w", res.Name, err)
			}
		}

		var toRegister []types.TargetDescription
		for _, id := range wantTargets {
			if !liveSet[id] {
				toRegister = append(toRegister, types.TargetDescription{
					Id: aws.String(id),
				})
			}
		}
		if len(toRegister) > 0 {
			if _, err := r.client.RegisterTargets(ctx, &elasticloadbalancingv2.RegisterTargetsInput{
				TargetGroupArn: aws.String(tgARN),
				Targets:        toRegister,
			}); err != nil {
				return nil, fmt.Errorf("register targets on %s: %w", res.Name, err)
			}
		}
	}

	return map[string]string{
		"id":  tgARN,
		"arn": tgARN,
	}, nil
}

func (r *TargetGroupReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := r.findTargetGroup(ctx, res.Name)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteTargetGroup(ctx, &elasticloadbalancingv2.DeleteTargetGroupInput{
		TargetGroupArn: live.TargetGroupArn,
	})
	return err
}
