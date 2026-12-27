package database

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/aws/smithy-go"
)

type RDSReconciler struct {
	client *rds.Client
}

func NewRDSReconciler(cfg aws.Config) *RDSReconciler {
	return &RDSReconciler{
		client: rds.NewFromConfig(cfg),
	}
}

func (r *RDSReconciler) Kind() string { return "RDSInstance" }

func rdsTags(name string) []types.Tag {
	return []types.Tag{
		{Key: aws.String("Name"), Value: aws.String(name)},
		{Key: aws.String("ManagedBy"), Value: aws.String("karnadhar")},
	}
}

func subnetGroupName(dbName string) string {
	return "karnadhar-" + strings.ToLower(dbName) + "-subnets"
}

func isRDSNotFound(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "DBInstanceNotFound", "DBSubnetGroupNotFoundFault":
			return true
		}
	}
	return false
}

func parseSubnetIDs(res manifest.ResourceManifest) []string {
	var out []string
	if raw, ok := res.Spec["subnetIds"]; ok && raw != nil {
		if items, ok := raw.([]any); ok {
			for _, item := range items {
				if s := strings.TrimSpace(fmt.Sprintf("%v", item)); s != "" {
					out = append(out, s)
				}
			}
		}
	}
	if csv := strings.TrimSpace(res.GetString("subnetIdsCsv", "")); csv != "" {
		for _, part := range strings.Split(csv, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func parseSGIDs(res manifest.ResourceManifest) []string {
	var out []string
	if raw, ok := res.Spec["securityGroupIds"]; ok && raw != nil {
		if items, ok := raw.([]any); ok {
			for _, item := range items {
				if s := strings.TrimSpace(fmt.Sprintf("%v", item)); s != "" {
					out = append(out, s)
				}
			}
		}
	}
	if csv := strings.TrimSpace(res.GetString("securityGroupIdsCsv", "")); csv != "" {
		for _, part := range strings.Split(csv, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (r *RDSReconciler) findDBInstance(ctx context.Context, id string) (*types.DBInstance, error) {
	out, err := r.client.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{
		DBInstanceIdentifier: aws.String(id),
	})
	if err != nil {
		if isRDSNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(out.DBInstances) == 0 {
		return nil, nil
	}
	return &out.DBInstances[0], nil
}

func (r *RDSReconciler) ensureDBSubnetGroup(ctx context.Context, dbName string, subnetIDs []string) (string, error) {
	if len(subnetIDs) < 2 {
		return "", fmt.Errorf("RDSInstance %q: at least 2 subnets across 2 Availability Zones are required (got %d)", dbName, len(subnetIDs))
	}

	groupName := subnetGroupName(dbName)
	_, err := r.client.DescribeDBSubnetGroups(ctx, &rds.DescribeDBSubnetGroupsInput{
		DBSubnetGroupName: aws.String(groupName),
	})
	if err != nil {
		if !isRDSNotFound(err) {
			return "", fmt.Errorf("describe db subnet group %s: %w", groupName, err)
		}
		if _, err := r.client.CreateDBSubnetGroup(ctx, &rds.CreateDBSubnetGroupInput{
			DBSubnetGroupName:        aws.String(groupName),
			DBSubnetGroupDescription: aws.String("Managed by Karnadhar for " + dbName),
			SubnetIds:                subnetIDs,
			Tags:                     rdsTags(groupName),
		}); err != nil {
			return "", fmt.Errorf("create db subnet group %s: %w", groupName, err)
		}
		return groupName, nil
	}

	if _, err := r.client.ModifyDBSubnetGroup(ctx, &rds.ModifyDBSubnetGroupInput{
		DBSubnetGroupName:        aws.String(groupName),
		DBSubnetGroupDescription: aws.String("Managed by Karnadhar for " + dbName),
		SubnetIds:                subnetIDs,
	}); err != nil {
		return "", fmt.Errorf("modify db subnet group %s: %w", groupName, err)
	}
	return groupName, nil
}

func (r *RDSReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantEngine := strings.TrimSpace(res.GetString("engine", "postgres"))
	wantClass := strings.TrimSpace(res.GetString("instanceClass", "db.t4g.micro"))
	wantStorage := int32(res.GetInt("allocatedStorage", 20))
	wantProtected := res.Lifecycle.PreventDestroy
	subnets := parseSubnetIDs(res)
	if len(subnets) < 2 {
		return engine.Diff{}, fmt.Errorf("RDSInstance %q: at least 2 subnetIds (or subnetIdsCsv) across 2 AZs are required", res.Name)
	}

	live, err := r.findDBInstance(ctx, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if live == nil {
		return engine.Diff{
			Action: engine.ActionCreate,
			Summary: fmt.Sprintf(
				"Create RDSInstance %q (engine=%s, class=%s, storage=%dGB, deletionProtection=%v)",
				res.Name, wantEngine, wantClass, wantStorage, wantProtected,
			),
		}, nil
	}

	if aws.ToString(live.Engine) != wantEngine {
		return engine.Diff{}, fmt.Errorf(
			"RDSInstance %q: engine is immutable (%s -> %s)",
			res.Name, aws.ToString(live.Engine), wantEngine,
		)
	}

	gotClass := aws.ToString(live.DBInstanceClass)
	gotStorage := aws.ToInt32(live.AllocatedStorage)
	gotProtected := aws.ToBool(live.DeletionProtection)
	if gotClass != wantClass || gotStorage < wantStorage || gotProtected != wantProtected {
		return engine.Diff{
			Action: engine.ActionUpdate,
			Summary: fmt.Sprintf(
				"Update RDSInstance %q (class: %s -> %s, storage: %dGB -> %dGB, deletionProtection: %v -> %v)",
				res.Name, gotClass, wantClass, gotStorage, wantStorage, gotProtected, wantProtected,
			),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("RDSInstance %q (%s) is up to date", res.Name, aws.ToString(live.DBInstanceIdentifier)),
	}, nil
}

func (r *RDSReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantEngine := strings.TrimSpace(res.GetString("engine", "postgres"))
	wantVersion := strings.TrimSpace(res.GetString("engineVersion", ""))
	wantClass := strings.TrimSpace(res.GetString("instanceClass", "db.t4g.micro"))
	wantStorage := int32(res.GetInt("allocatedStorage", 20))
	wantDBName := strings.TrimSpace(res.GetString("dbName", "appdb"))
	wantUser := strings.TrimSpace(res.GetString("masterUsername", "postgres"))
	wantPublic := res.GetBool("publiclyAccessible", false)
	wantProtected := res.Lifecycle.PreventDestroy
	manageSecret := res.GetBool("manageMasterUserPassword", true)
	passwordEnv := strings.TrimSpace(res.GetString("masterPasswordEnv", ""))
	subnets := parseSubnetIDs(res)
	sgIDs := parseSGIDs(res)

	dbSubGroup, err := r.ensureDBSubnetGroup(ctx, res.Name, subnets)
	if err != nil {
		return nil, err
	}

	live, err := r.findDBInstance(ctx, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		input := &rds.CreateDBInstanceInput{
			DBInstanceIdentifier: aws.String(res.Name),
			Engine:               aws.String(wantEngine),
			DBInstanceClass:      aws.String(wantClass),
			AllocatedStorage:     aws.Int32(wantStorage),
			DBName:               aws.String(wantDBName),
			MasterUsername:       aws.String(wantUser),
			DBSubnetGroupName:    aws.String(dbSubGroup),
			PubliclyAccessible:   aws.Bool(wantPublic),
			DeletionProtection:   aws.Bool(wantProtected),
			Tags:                 rdsTags(res.Name),
		}
		if wantVersion != "" {
			input.EngineVersion = aws.String(wantVersion)
		}
		if len(sgIDs) > 0 {
			input.VpcSecurityGroupIds = sgIDs
		}

		if passwordEnv != "" {
			pw := os.Getenv(passwordEnv)
			if pw == "" {
				return nil, fmt.Errorf("RDSInstance %q: environment variable %s is empty", res.Name, passwordEnv)
			}
			input.MasterUserPassword = aws.String(pw)
		} else if manageSecret {
			input.ManageMasterUserPassword = aws.Bool(true)
		} else {
			return nil, fmt.Errorf("RDSInstance %q: set manageMasterUserPassword: true or masterPasswordEnv", res.Name)
		}

		fmt.Printf("Creating RDSInstance %q (this typically takes 5-10 minutes)...\n", res.Name)
		out, err := r.client.CreateDBInstance(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("create rds instance %s: %w", res.Name, err)
		}
		live = out.DBInstance

		waiter := rds.NewDBInstanceAvailableWaiter(r.client)
		if err := waiter.Wait(ctx, &rds.DescribeDBInstancesInput{
			DBInstanceIdentifier: aws.String(res.Name),
		}, 20*time.Minute); err != nil {
			return nil, fmt.Errorf("wait for rds instance %s available: %w", res.Name, err)
		}

		if refreshed, err := r.findDBInstance(ctx, res.Name); err == nil && refreshed != nil {
			live = refreshed
		}
	} else {
		if aws.ToString(live.Engine) != wantEngine {
			return nil, fmt.Errorf(
				"RDSInstance %q: engine is immutable (%s -> %s)",
				res.Name, aws.ToString(live.Engine), wantEngine,
			)
		}
		gotClass := aws.ToString(live.DBInstanceClass)
		gotStorage := aws.ToInt32(live.AllocatedStorage)
		gotProtected := aws.ToBool(live.DeletionProtection)
		if gotClass != wantClass || gotStorage < wantStorage || gotProtected != wantProtected {
			modInput := &rds.ModifyDBInstanceInput{
				DBInstanceIdentifier: aws.String(res.Name),
				ApplyImmediately:     aws.Bool(true),
			}
			if gotClass != wantClass {
				modInput.DBInstanceClass = aws.String(wantClass)
			}
			if gotStorage < wantStorage {
				modInput.AllocatedStorage = aws.Int32(wantStorage)
			}
			if gotProtected != wantProtected {
				modInput.DeletionProtection = aws.Bool(wantProtected)
			}
			if _, err := r.client.ModifyDBInstance(ctx, modInput); err != nil {
				return nil, fmt.Errorf("modify rds instance %s: %w", res.Name, err)
			}
			waiter := rds.NewDBInstanceAvailableWaiter(r.client)
			if err := waiter.Wait(ctx, &rds.DescribeDBInstancesInput{
				DBInstanceIdentifier: aws.String(res.Name),
			}, 20*time.Minute); err != nil {
				return nil, fmt.Errorf("wait for rds instance %s modification: %w", res.Name, err)
			}
			if refreshed, err := r.findDBInstance(ctx, res.Name); err == nil && refreshed != nil {
				live = refreshed
			}
		}
	}

	endpoint := ""
	port := ""
	if live.Endpoint != nil {
		endpoint = aws.ToString(live.Endpoint.Address)
		port = fmt.Sprintf("%d", aws.ToInt32(live.Endpoint.Port))
	}

	return map[string]string{
		"id":       aws.ToString(live.DBInstanceIdentifier),
		"endpoint": endpoint,
		"port":     port,
	}, nil
}

func (r *RDSReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := r.findDBInstance(ctx, res.Name)
	if err != nil {
		return err
	}

	skipSnapshot := res.GetBool("skipFinalSnapshot", true)
	if live != nil {
		delInput := &rds.DeleteDBInstanceInput{
			DBInstanceIdentifier:   aws.String(res.Name),
			SkipFinalSnapshot:      aws.Bool(skipSnapshot),
			DeleteAutomatedBackups: aws.Bool(true),
		}
		if !skipSnapshot {
			delInput.FinalDBSnapshotIdentifier = aws.String(fmt.Sprintf(
				"%s-final-%d", res.Name, time.Now().UTC().Unix(),
			))
		}

		fmt.Printf("Deleting RDSInstance %q (this typically takes 5-10 minutes)...\n", res.Name)
		if _, err := r.client.DeleteDBInstance(ctx, delInput); err != nil && !isRDSNotFound(err) {
			return fmt.Errorf("delete rds instance %s: %w", res.Name, err)
		}

		waiter := rds.NewDBInstanceDeletedWaiter(r.client)
		if err := waiter.Wait(ctx, &rds.DescribeDBInstancesInput{
			DBInstanceIdentifier: aws.String(res.Name),
		}, 20*time.Minute); err != nil {
			return fmt.Errorf("wait for rds insatnce %s deleted: %w", res.Name, err)
		}
	}

	// Clean up auto-managed DBSubnetGroup after the instance is fully deleted
	groupName := subnetGroupName(res.Name)
	if _, err := r.client.DeleteDBSubnetGroup(ctx, &rds.DeleteDBSubnetGroupInput{
		DBSubnetGroupName: aws.String(groupName),
	}); err != nil && !isRDSNotFound(err) {
		return fmt.Errorf("delete db subnet group %s: %w", groupName, err)
	}

	return nil
}
