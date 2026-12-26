package aws

import (
	"context"
	"fmt"
	"path/filepath"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/adu013/karnadhar/internal/migration"
	"github.com/adu013/karnadhar/internal/provider/aws/amplify"
	"github.com/adu013/karnadhar/internal/provider/aws/compute"
	"github.com/adu013/karnadhar/internal/provider/aws/database"
	ecssystem "github.com/adu013/karnadhar/internal/provider/aws/ecs"
	elbsystem "github.com/adu013/karnadhar/internal/provider/aws/elb"
	iamsystem "github.com/adu013/karnadhar/internal/provider/aws/iam"
	"github.com/adu013/karnadhar/internal/provider/aws/lambda"
	networking "github.com/adu013/karnadhar/internal/provider/aws/networking"
	route53system "github.com/adu013/karnadhar/internal/provider/aws/route53"
	"github.com/adu013/karnadhar/internal/provider/aws/storage"
)

// RegisterAll initializes the AWS SDK for cfg.Region
// and registers all AWS reconcilers with eng.
func Setup(ctx context.Context, dir string, cfg manifest.ProjectConfig) (migration.Store, *engine.Engine, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, nil, fmt.Errorf("loacl aws config: %w", err)
	}

	var store migration.Store
	switch cfg.Backend {
	case "local":
		store = migration.NewLocalStore(filepath.Join(dir, "migrations"))
	case "s3":
		s3Store, err := NewZeroConfigS3Store(ctx, awsCfg, cfg.Project, cfg.Environment, cfg.StateBucket)
		if err != nil {
			return nil, nil, err
		}
		store = s3Store
	default:
		return nil, nil, fmt.Errorf("unsupported backend %q (supported: s3, loacl)", cfg.Backend)
	}

	eng := engine.New(store)

	// Register cloud resource reconcilers
	eng.Register(storage.NewS3BucketReconciler(awsCfg))
	eng.Register(iamsystem.NewPolicyReconciler(awsCfg))
	eng.Register(iamsystem.NewRoleReconciler(awsCfg))
	eng.Register(networking.NewVPCReconciler(awsCfg))
	eng.Register(networking.NewSubnetReconciler(awsCfg))
	eng.Register(networking.NewInternetGatewayReconciler(awsCfg))
	eng.Register(networking.NewRouteTableReconciler(awsCfg))
	eng.Register(networking.NewSecurityGroupReconciler(awsCfg))
	eng.Register(compute.NewEC2Reconciler(awsCfg))
	eng.Register(elbsystem.NewListenerReconciler(awsCfg))
	eng.Register(elbsystem.NewTargetGroupReconciler(awsCfg))
	eng.Register(elbsystem.NewLoadBalancerReconciler(awsCfg))
	eng.Register(database.NewRDSReconciler(awsCfg))
	eng.Register(route53system.NewHostedZoneReconciler(awsCfg))
	eng.Register(route53system.NewRecordReconciler(awsCfg))
	eng.Register(ecssystem.NewClusterReconciler(awsCfg))
	eng.Register(ecssystem.NewServiceReconciler(awsCfg))
	eng.Register(lambda.NewFunctionReconciler(awsCfg))
	eng.Register(amplify.NewAppReconciler(awsCfg))

	return store, eng, nil
}
