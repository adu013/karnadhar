package elb

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
)

type ListenerReconciler struct {
	client *elasticloadbalancingv2.Client
}

func NewListenerReconciler(cfg aws.Config) *ListenerReconciler {
	return &ListenerReconciler{
		client: elasticloadbalancingv2.NewFromConfig(cfg),
	}
}

func (r *ListenerReconciler) Kind() string { return "Listener" }

func buildDefaultAction(res manifest.ResourceManifest) types.Action {
	tgARN := strings.TrimSpace(res.GetString("targetGroupArn", ""))
	if tgARN != "" {
		return types.Action{
			Type:           types.ActionTypeEnumForward,
			TargetGroupArn: aws.String(tgARN),
		}
	}
	status := strings.TrimSpace(res.GetString("fixedResponseStatusCode", "200"))
	body := res.GetString("fixedResponseBody", "OK")
	return types.Action{
		Type: types.ActionTypeEnumFixedResponse,
		FixedResponseConfig: &types.FixedResponseActionConfig{
			StatusCode:  aws.String(status),
			ContentType: aws.String("text/plain"),
			MessageBody: aws.String(body),
		},
	}
}

func (r *ListenerReconciler) findListener(ctx context.Context, albARN string, port int32) (*types.Listener, error) {
	out, err := r.client.DescribeListeners(ctx, &elasticloadbalancingv2.DescribeListenersInput{
		LoadBalancerArn: aws.String(albARN),
	})
	if err != nil {
		var notFound *types.LoadBalancerNotFoundException
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, err
	}
	for i := range out.Listeners {
		if aws.ToInt32(out.Listeners[i].Port) == port {
			return &out.Listeners[i], nil
		}
	}
	return nil, nil
}

func listenerDrifted(live *types.Listener, wantProto, wantCert string, wantAction types.Action) bool {
	if string(live.Protocol) != wantProto {
		return true
	}
	liveCert := ""
	if len(live.Certificates) > 0 {
		liveCert = aws.ToString(live.Certificates[0].CertificateArn)
	}
	if liveCert != wantCert {
		return true
	}
	if len(live.DefaultActions) == 0 || live.DefaultActions[0].Type != wantAction.Type {
		return true
	}
	if wantAction.Type == types.ActionTypeEnumForward {
		return aws.ToString(live.DefaultActions[0].TargetGroupArn) != aws.ToString(wantAction.TargetGroupArn)
	}
	cfg := live.DefaultActions[0].FixedResponseConfig
	if cfg == nil {
		return true
	}
	return aws.ToString(cfg.StatusCode) != aws.ToString(wantAction.FixedResponseConfig.StatusCode) ||
		aws.ToString(cfg.MessageBody) != aws.ToString(wantAction.FixedResponseConfig.MessageBody)
}

func (r *ListenerReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	albARN := strings.TrimSpace(res.GetString("loadBalancerArn", ""))
	if albARN == "" {
		return engine.Diff{}, fmt.Errorf("Listener %q: spec.loacBalancerArn is required", res.Name)
	}
	port := int32(res.GetInt("port", 80))
	proto := strings.ToUpper(strings.TrimSpace(res.GetString("protocol", "HTTP")))
	certARN := strings.TrimSpace(res.GetString("certificateArn", ""))
	wantAction := buildDefaultAction(res)

	if strings.HasPrefix(albARN, "${") {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create Listener %q (%s:%d)", res.Name, proto, port),
		}, nil
	}

	live, err := r.findListener(ctx, albARN, port)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("describe listeners for %s: %w", res.Name, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create Listener %q (%s:%d)", res.Name, proto, port),
		}, nil
	}

	arn := aws.ToString(live.ListenerArn)
	if listenerDrifted(live, proto, certARN, wantAction) {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update Listener %q (%s) protocol/cert/action", res.Name, arn),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("Listener %q (%s) is up to date", res.Name, arn),
	}, nil
}

func (r *ListenerReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	albARN := strings.TrimSpace(res.GetString("loadBalancerArn", ""))
	if albARN == "" {
		return nil, fmt.Errorf("Listener %q: spec.loadBalancerArn is required", res.Name)
	}
	port := int32(res.GetInt("port", 80))
	proto := strings.ToUpper(strings.TrimSpace(res.GetString("protocol", "HTTP")))
	certARN := strings.TrimSpace(res.GetString("certificateARN", ""))
	wantAction := buildDefaultAction(res)

	var certs []types.Certificate
	if certARN != "" {
		certs = []types.Certificate{{CertificateArn: aws.String(certARN)}}
	}

	live, err := r.findListener(ctx, albARN, port)
	if err != nil {
		return nil, fmt.Errorf("describe listeners for %s: %w", res.Name, err)
	}

	if live == nil {
		input := &elasticloadbalancingv2.CreateListenerInput{
			LoadBalancerArn: aws.String(albARN),
			Port:            aws.Int32(port),
			Protocol:        types.ProtocolEnum(proto),
			DefaultActions:  []types.Action{wantAction},
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		}
		if len(certs) > 0 {
			input.Certificates = certs
		}
		out, err := r.client.CreateListener(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("create listener %s: %w", res.Name, err)
		}
		arn := aws.ToString(out.Listeners[0].ListenerArn)
		return map[string]string{"id": arn, "arn": arn}, nil
	}

	arn := aws.ToString(live.ListenerArn)
	modInput := &elasticloadbalancingv2.ModifyListenerInput{
		ListenerArn:    aws.String(arn),
		Port:           aws.Int32(port),
		Protocol:       types.ProtocolEnum(proto),
		DefaultActions: []types.Action{wantAction},
	}
	if len(certs) > 0 {
		modInput.Certificates = certs
	}
	if _, err := r.client.ModifyListener(ctx, modInput); err != nil {
		return nil, fmt.Errorf("modify listener %s: %w", res.Name, err)
	}
	return map[string]string{"id": arn, "arn": arn}, nil
}

func (r *ListenerReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	albARN := strings.TrimSpace(res.GetString("loadBalancerArn", ""))
	if albARN == "" || strings.HasPrefix(albARN, "${") {
		return nil
	}
	if strings.HasPrefix(albARN, "${Loadbalancer.") {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(albARN, "${LoadBalancer."), "}"), ".")
		if len(parts) > 0 && parts[0] != "" {
			out, err := r.client.DescribeLoadBalancers(ctx, &elasticloadbalancingv2.DescribeLoadBalancersInput{
				Names: []string{parts[0]},
			})
			if err != nil {
				var notFound *types.LoadBalancerNotFoundException
				if errors.As(err, &notFound) {
					return nil
				}
				return err
			}
			if len(out.LoadBalancers) == 0 {
				return nil
			}
			albARN = aws.ToString(out.LoadBalancers[0].LoadBalancerArn)
		}
	}
	port := int32(res.GetInt("port", 80))
	live, err := r.findListener(ctx, albARN, port)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteListener(ctx, &elasticloadbalancingv2.DeleteListenerInput{
		ListenerArn: live.ListenerArn,
	})
	return err
}
