package ecs

import (
	"context"
	"fmt"
	"strings"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

type ClusterReconciler struct {
	client *ecs.Client
}

func NewClusterReconciler(cfg aws.Config) *ClusterReconciler {
	return &ClusterReconciler{
		client: ecs.NewFromConfig(cfg),
	}
}

func (r *ClusterReconciler) Kind() string { return "ECSCluster" }

func (r *ClusterReconciler) findCluster(ctx context.Context, name string) (*types.Cluster, error) {
	out, err := r.client.DescribeClusters(ctx, &ecs.DescribeClustersInput{
		Clusters: []string{name},
		Include:  []types.ClusterField{types.ClusterFieldSettings},
	})
	if err != nil {
		return nil, err
	}
	for i := range out.Clusters {
		c := &out.Clusters[i]
		if aws.ToString(c.ClusterName) == name && aws.ToString(c.Status) == "ACTIVE" {
			return c, nil
		}
	}
	return nil, nil
}

func insightsValue(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

func (r *ClusterReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantInsights := insightsValue(res.GetBool("containerInsights", false))

	live, err := r.findCluster(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("describe ecs cluster %s: %w", res.Name, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create ECSCluster %q (containerInsights=%s)", res.Name, wantInsights),
		}, nil
	}

	liveInsights := "disabled"
	for _, s := range live.Settings {
		if s.Name == types.ClusterSettingNameContainerInsights {
			liveInsights = strings.ToLower(aws.ToString(s.Value))
		}
	}

	arn := aws.ToString(live.ClusterArn)
	if liveInsights != wantInsights {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update ECSCluster %q (%s) conatinerInsighhts (%s -> %s)", res.Name, arn, liveInsights, wantInsights),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("ECSCluster %q (%s) is up to date", res.Name, arn),
	}, nil
}

func (r *ClusterReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantInsights := insightsValue(res.GetBool("containerInsights", false))
	settings := []types.ClusterSetting{
		{
			Name:  types.ClusterSettingNameContainerInsights,
			Value: aws.String(wantInsights),
		},
	}

	live, err := r.findCluster(ctx, res.Name)
	if err != nil {
		return nil, fmt.Errorf("describe ecs cluster %s: %w", res.Name, err)
	}

	if live == nil {
		out, err := r.client.CreateCluster(ctx, &ecs.CreateClusterInput{
			ClusterName: aws.String(res.Name),
			Settings:    settings,
			Tags: []types.Tag{
				{Key: aws.String("karnadhar.dev/managed-by"), Value: aws.String("karnadhar")},
				{Key: aws.String("karnadhar.dev/name"), Value: aws.String(res.Name)},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create ecs cluster %s: %w", res.Name, err)
		}
		arn := aws.ToString(out.Cluster.ClusterArn)
		return map[string]string{
			"id":   arn,
			"arn":  arn,
			"name": res.Name,
		}, nil
	}

	if _, err := r.client.UpdateClusterSettings(ctx, &ecs.UpdateClusterSettingsInput{
		Cluster:  aws.String(res.Name),
		Settings: settings,
	}); err != nil {
		return nil, fmt.Errorf("update ecs cluster %s %w", res.Name, err)
	}

	arn := aws.ToString(live.ClusterArn)
	return map[string]string{
		"id":   arn,
		"arn":  arn,
		"name": res.Name,
	}, nil
}

func (r *ClusterReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := r.findCluster(ctx, res.Name)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteCluster(ctx, &ecs.DeleteClusterInput{
		Cluster: live.ClusterArn,
	})
	return err
}
