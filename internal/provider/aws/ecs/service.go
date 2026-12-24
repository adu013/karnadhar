package ecs

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

type ServiceReconciler struct {
	client *ecs.Client
}

func NewServiceReconciler(cfg aws.Config) *ServiceReconciler {
	return &ServiceReconciler{
		client: ecs.NewFromConfig(cfg),
	}
}

func (r *ServiceReconciler) Kind() string { return "ECSService" }

func getStringSlice(res manifest.ResourceManifest, key string) []string {
	v, ok := res.Spec[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch items := v.(type) {
	case string:
		for _, part := range strings.Split(items, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, s := range items {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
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

func getEnvPairs(res manifest.ResourceManifest) []types.KeyValuePair {
	raw, ok := res.Spec["environment"].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pairs := make([]types.KeyValuePair, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, types.KeyValuePair{
			Name:  aws.String(k),
			Value: aws.String(fmt.Sprintf("%v", raw[k])),
		})
	}
	return pairs
}

func (r *ServiceReconciler) findService(ctx context.Context, cluster, serviceName string) (*types.Service, error) {
	out, err := r.client.DescribeServices(ctx, &ecs.DescribeServicesInput{
		Cluster:  aws.String(cluster),
		Services: []string{serviceName},
	})
	if err != nil {
		var notFound *types.ClusterNotFoundException
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, err
	}
	for i := range out.Services {
		svc := &out.Services[i]
		if aws.ToString(svc.ServiceName) == serviceName && aws.ToString(svc.Status) == "ACTIVE" {
			return svc, nil
		}
	}
	return nil, nil
}

func (r *ServiceReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	cluster := strings.TrimSpace(res.GetString("cluster", ""))
	if cluster == "" {
		return engine.Diff{}, fmt.Errorf("ECSService %q: spec.cluster is required", res.Name)
	}
	image := strings.TrimSpace(res.GetString("image", ""))
	if image == "" {
		return engine.Diff{}, fmt.Errorf("ECSService %q: spec.image is required", res.Name)
	}
	subnets := getStringSlice(res, "subnets")
	if len(subnets) == 0 {
		return engine.Diff{}, fmt.Errorf("ECSService %q: spec.subnets is required", res.Name)
	}

	desired := int32(res.GetInt("desiredCount", 1))
	cpu := strings.TrimSpace(res.GetString("cpu", "256"))
	memory := strings.TrimSpace(res.GetString("memory", "512"))
	port := int32(res.GetInt("containerPort", 80))
	sgs := getStringSlice(res, "securityGroups")
	tgARN := strings.TrimSpace(res.GetString("targetGroupArn", ""))
	wantEnv := getEnvPairs(res)

	if strings.HasPrefix(cluster, "${") {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create ECSService %q (image=%s, desired=%d)", res.Name, image, desired),
		}, nil
	}

	live, err := r.findService(ctx, cluster, res.Name)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("describe ecs service %s: %w", res.Name, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create ECSService %q (image=%s, desired=%d)", res.Name, image, desired),
		}, nil
	}

	drifted := live.DesiredCount != desired

	if live.NetworkConfiguration != nil && live.NetworkConfiguration.AwsvpcConfiguration != nil {
		net := live.NetworkConfiguration.AwsvpcConfiguration
		liveSubnets := append([]string(nil), net.Subnets...)
		sort.Strings(liveSubnets)
		liveSGs := append([]string(nil), net.SecurityGroups...)
		sort.Strings(liveSGs)
		if fmt.Sprint(liveSubnets) != fmt.Sprint(subnets) || fmt.Sprint(liveSGs) != fmt.Sprint(sgs) {
			drifted = true
		}
	}

	liveTG := ""
	if len(live.LoadBalancers) > 0 {
		liveTG = aws.ToString(live.LoadBalancers[0].TargetGroupArn)
	}
	if !strings.HasPrefix(tgARN, "${") && liveTG != tgARN {
		drifted = true
	}

	if !drifted && live.TaskDefinition != nil {
		tdOut, err := r.client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
			TaskDefinition: live.TaskDefinition,
		})
		if err == nil && tdOut.TaskDefinition != nil {
			td := tdOut.TaskDefinition
			if aws.ToString(td.Cpu) != cpu || aws.ToString(td.Memory) != memory || len(td.ContainerDefinitions) == 0 {
				drifted = true
			} else {
				cd := td.ContainerDefinitions[0]
				if aws.ToString(cd.Image) != image {
					drifted = true
				}
				if len(cd.PortMappings) == 0 || aws.ToInt32(cd.PortMappings[0].ContainerPort) != port {
					drifted = true
				}
				liveEnv := append([]types.KeyValuePair(nil), cd.Environment...)
				sort.Slice(liveEnv, func(i, j int) bool {
					return aws.ToString(liveEnv[i].Name) < aws.ToString(liveEnv[j].Name)
				})
				if fmt.Sprint(liveEnv) != fmt.Sprint(wantEnv) {
					drifted = true
				}
			}
		}
	}

	arn := aws.ToString(live.ServiceArn)
	if drifted {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update ECSService %q (%s) task/network/desiredCount", res.Name, arn),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("ECSService %q (%s) is up to date", res.Name, arn),
	}, nil
}

func (r *ServiceReconciler) registerTaskDef(ctx context.Context, res manifest.ResourceManifest) (string, error) {
	containerName := strings.TrimSpace(res.GetString("containerName", res.Name))
	image := strings.TrimSpace(res.GetString("image", ""))
	cpu := strings.TrimSpace(res.GetString("cpu", "256"))
	memory := strings.TrimSpace(res.GetString("memory", "512"))
	port := int32(res.GetInt("containerPort", 80))
	execRole := strings.TrimSpace(res.GetString("executionRoleArn", ""))
	taskRole := strings.TrimSpace(res.GetString("taskRoleArn", ""))

	input := &ecs.RegisterTaskDefinitionInput{
		Family:                  aws.String(res.Name),
		NetworkMode:             types.NetworkModeAwsvpc,
		RequiresCompatibilities: []types.Compatibility{types.CompatibilityFargate},
		Cpu:                     aws.String(cpu),
		Memory:                  aws.String(memory),
		ContainerDefinitions: []types.ContainerDefinition{
			{
				Name:      aws.String(containerName),
				Image:     aws.String(image),
				Essential: aws.Bool(true),
				PortMappings: []types.PortMapping{
					{
						ContainerPort: aws.Int32(port),
						Protocol:      types.TransportProtocolTcp,
					},
				},
				Environment: getEnvPairs(res),
			},
		},
		Tags: []types.Tag{
			{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
			{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
		},
	}
	if execRole != "" {
		input.ExecutionRoleArn = aws.String(execRole)
	}
	if taskRole != "" {
		input.TaskRoleArn = aws.String(taskRole)
	}

	out, err := r.client.RegisterTaskDefinition(ctx, input)
	if err != nil {
		return "", err
	}
	return aws.ToString(out.TaskDefinition.TaskDefinitionArn), nil
}

func (r *ServiceReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	cluster := strings.TrimSpace(res.GetString("cluster", ""))
	if cluster == "" {
		return nil, fmt.Errorf("ECSService %q: spec.cluster is required", res.Name)
	}
	if strings.TrimSpace(res.GetString("image", "")) == "" {
		return nil, fmt.Errorf("ECSService %q: spec.image is required", res.Name)
	}
	subnets := getStringSlice(res, "subnets")
	if len(subnets) == 0 {
		return nil, fmt.Errorf("ECSService %q: spec.subnets is required", res.Name)
	}

	desired := int32(res.GetInt("desiredCount", 1))
	sgs := getStringSlice(res, "securityGroups")
	containerName := strings.TrimSpace(res.GetString("containerName", res.Name))
	port := int32(res.GetInt("containerPort", 80))
	tgARN := strings.TrimSpace(res.GetString("targetGroupArn", ""))

	assignPublic := types.AssignPublicIpDisabled
	if res.GetBool("assignPublicIp", false) {
		assignPublic = types.AssignPublicIpEnabled
	}

	tdARN, err := r.registerTaskDef(ctx, res)
	if err != nil {
		return nil, fmt.Errorf("register task definition %s: %w", res.Name, err)
	}

	netCfg := &types.NetworkConfiguration{
		AwsvpcConfiguration: &types.AwsVpcConfiguration{
			Subnets:        subnets,
			SecurityGroups: sgs,
			AssignPublicIp: assignPublic,
		},
	}

	var lbs []types.LoadBalancer
	if tgARN != "" {
		lbs = []types.LoadBalancer{
			{
				TargetGroupArn: aws.String(tgARN),
				ContainerName:  aws.String(containerName),
				ContainerPort:  aws.Int32(port),
			},
		}
	}

	live, err := r.findService(ctx, cluster, res.Name)
	if err != nil {
		return nil, fmt.Errorf("describe ecs service %s: %w", res.Name, err)
	}

	if live == nil {
		createInput := &ecs.CreateServiceInput{
			Cluster:              aws.String(cluster),
			ServiceName:          aws.String(res.Name),
			TaskDefinition:       aws.String(tdARN),
			DesiredCount:         aws.Int32(desired),
			LaunchType:           types.LaunchTypeFargate,
			NetworkConfiguration: netCfg,
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		}
		if len(lbs) > 0 {
			createInput.LoadBalancers = lbs
		}
		out, err := r.client.CreateService(ctx, createInput)
		if err != nil {
			return nil, fmt.Errorf("create ecs service %s: %w", res.Name, err)
		}
		arn := aws.ToString(out.Service.ServiceArn)
		return map[string]string{
			"id":                arn,
			"arn":               arn,
			"taskDefinitionArn": tdARN,
		}, nil
	}

	updateInput := &ecs.UpdateServiceInput{
		Cluster:              aws.String(cluster),
		Service:              aws.String(res.Name),
		TaskDefinition:       aws.String(tdARN),
		DesiredCount:         aws.Int32(desired),
		NetworkConfiguration: netCfg,
		ForceNewDeployment:   true,
	}
	if len(lbs) > 0 {
		updateInput.LoadBalancers = lbs
	}
	out, err := r.client.UpdateService(ctx, updateInput)
	if err != nil {
		return nil, fmt.Errorf("update ecs service %s: %w", res.Name, err)
	}
	arn := aws.ToString(out.Service.ServiceArn)
	return map[string]string{
		"id":                arn,
		"arn":               arn,
		"taskDefinitionArn": tdARN,
	}, nil
}

func (r *ServiceReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	cluster := strings.TrimSpace(res.GetString("cluster", ""))
	if cluster == "" {
		return nil
	}
	if strings.HasPrefix(cluster, "${ECSCluster.") {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(cluster, "${ECSCluster."), "}"), ".")
		if len(parts) > 0 && parts[0] != "" {
			cluster = parts[0]
		}
	}

	live, err := r.findService(ctx, cluster, res.Name)
	if err != nil || live == nil {
		return err
	}

	if _, err := r.client.DeleteService(ctx, &ecs.DeleteServiceInput{
		Cluster: aws.String(cluster),
		Service: aws.String(res.Name),
		Force:   aws.Bool(true),
	}); err != nil {
		return err
	}

	// Wait until service reaches INACTIVE so ECSCluster.Destroy succeeds immediately after
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
		rem, err := r.findService(ctx, cluster, res.Name)
		if err != nil || rem == nil {
			return nil
		}
	}
	return fmt.Errorf("timed out waiting for ECSService %q to become INACTIVE", res.Name)
}
