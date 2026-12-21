package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/adu013/karnadhar/internal/migration"
	awsprovider "github.com/adu013/karnadhar/internal/provider/aws"
	compute "github.com/adu013/karnadhar/internal/provider/aws/compute"
	"github.com/adu013/karnadhar/internal/provider/aws/database"
	networking "github.com/adu013/karnadhar/internal/provider/aws/networking"
)

const version = "0.8.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	if cmd == "version" || cmd == "--version" || cmd == "-v" {
		fmt.Printf("kd version %s\n", version)
		return
	}

	if cmd == "help" || cmd == "--help" || cmd == "-h" {
		printUsage()
		return
	}

	localMode := false
	for _, arg := range os.Args[2:] {
		if arg == "--local" {
			localMode = true
		}
	}

	workDir, err := os.Getwd()
	if err != nil {
		fatal("failed to get working directory")
	}

	ctx := context.Background()

	// Load optinal config.yaml (defaults to region: us-east-1, backend : s3)
	projCfg, err := manifest.LoadConfig(workDir)
	if err != nil {
		fatal("%v", err)
	}
	if projCfg.Backend == "local" {
		localMode = true
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(projCfg.Region))
	if err != nil && !localMode {
		fatal("failed to load aws config: %v", err)
	}

	var store migration.Store
	if localMode {
		store = migration.NewLocalStore(filepath.Join(workDir, "migrations"))
	} else {
		store, err = migration.NewZeroConfigS3Store(ctx, awsCfg, projCfg.Project, projCfg.Environment, projCfg.StateBucket)
		if err != nil {
			fatal("%v", err)
		}
	}

	// `karnadhar status` works offline without calling the AWS APIs
	if cmd == "status" {
		runStatus(ctx, store)
		return
	}

	if cmd == "unlock" {
		mgr := migration.NewManager(store)
		if err := mgr.Unlock(ctx); err != nil {
			fatal("failed to release lock: %v", err)
		}
		fmt.Printf("Lock released at %s\n", store.Location())
		return
	}

	// Load all *.kd.yaml manifest in the user's current working directory
	resources, err := manifest.LoadDir(workDir)
	if err != nil {
		fatal("%v", err)
	}
	if len(resources) == 0 && cmd != "adopt" {
		fatal("no *.kd.yaml files found in %s", workDir)
	}

	// Write engine & register cloud resource reconcilers
	eng := engine.New(store)
	eng.Register(awsprovider.NewS3BucketReconciler(awsCfg))
	eng.Register(networking.NewVPCReconciler(awsCfg))
	eng.Register(networking.NewSubnetReconciler(awsCfg))
	eng.Register(networking.NewInternetGatewayReconciler(awsCfg))
	eng.Register(networking.NewRouteTableReconciler(awsCfg))
	eng.Register(networking.NewSecurityGroupReconciler(awsCfg))
	eng.Register(compute.NewEC2Reconciler(awsCfg))
	eng.Register(database.NewRDSReconciler(awsCfg))

	switch cmd {
	case "adopt":
		runAdopt(ctx, eng, workDir, resources)
	case "plan":
		runPlan(ctx, eng, resources)
	case "migrate":
		runMigrate(ctx, eng, resources)
	case "destroy":
		runDestroy(ctx, eng, resources)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func runPlan(ctx context.Context, eng *engine.Engine, resources []manifest.ResourceManifest) {
	items, err := eng.Plan(ctx, resources)
	if err != nil {
		fatal("plan failed: v", err)
	}

	changes := 0
	for _, item := range items {
		symbol := "~"
		switch item.Diff.Action {
		case engine.ActionCreate:
			symbol = "+"
			changes++
		case engine.ActionUpdate, engine.ActionReplace:
			symbol = "+"
			changes++
		case engine.ActionDelete:
			symbol = "-"
			changes++
		case engine.ActionNoop:
			symbol = "="
		}
		fmt.Printf("  [%s] %s\n", symbol, item.Diff.Summary)
	}
	fmt.Printf("\nPlan: %d changes(s) to apply.\n", changes)
}

func runMigrate(ctx context.Context, eng *engine.Engine, resources []manifest.ResourceManifest) {
	prefix, updates, err := eng.Migrate(ctx, resources)
	if err != nil {
		fatal("migration failed: %v", err)
	}
	if len(updates) == 0 {
		fmt.Println("No changes detected. Infrastructure is up to date")
		return
	}

	loc := eng.BackendLocation()
	for _, u := range updates {
		fmt.Printf("  [%s] %s/%s -> %s\n", u.Action, u.Kind, u.Name, u.CloudID)
	}
	fmt.Printf("\nMigration %s applied!\n", prefix)
	fmt.Printf("  - %s%s-update.csv\n", loc, prefix)
	fmt.Printf("  - %s%s-state.csv\n", loc, prefix)
	fmt.Printf("  - %sapplied.csv\n", loc)
}

func runDestroy(ctx context.Context, eng *engine.Engine, resources []manifest.ResourceManifest) {
	prefix, updates, err := eng.Destroy(ctx, resources)
	if err != nil {
		fatal("destroy failed: %v", err)
	}
	if len(updates) == 0 {
		fmt.Println("Nothing to destroy")
		return
	}

	for _, u := range updates {
		fmt.Printf("  [%s] %s/%s (%s)\n", u.Action, u.Kind, u.Name, u.CloudID)
	}
	fmt.Printf("\nDestroy migration %s recorded in %s.\n", prefix, eng.BackendLocation())
}

func runStatus(ctx context.Context, store migration.Store) {
	mgr := migration.NewManager(store)
	records, err := mgr.ListApplied(ctx)
	if err != nil {
		fatal("failed to read applied migrations: %v", err)
	}
	if len(records) == 0 {
		fmt.Println("No migrations applied yet.")
		return
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "VERSION\tAPPLIED AT\tACTOR\tSTATUS\tCHECKSUM")
	for _, r := range records {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Version, r.AppliedAt, r.AppliedBy, r.Status, r.Checksum)
	}
	w.Flush()
}

func runAdopt(ctx context.Context, eng *engine.Engine, workDir string, existing []manifest.ResourceManifest) {
	// Parse positional args: karnadhar adopt <Kind> <name> <cloud-id> [--out file.kd.yaml]
	var positional []string
	outFile := "adopted.kd.yaml"

	args := os.Args[2:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--local":
			continue
		case "--out", "-o":
			if i+1 >= len(args) {
				fatal("--out requires a filename")
			}
			outFile = args[i+1]
			i++
		default:
			positional = append(positional, args[i])
		}
	}

	if len(positional) < 3 {
		fatal("usage: karnadhar adopt <Kind> <name> <cloud-id> [--out adopted.kd.yaml]")
	}

	kind, name, cloudID := positional[0], positional[1], positional[2]
	outPath := outFile
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(workDir, outFile)
	}

	prefix, res, err := eng.Adopt(ctx, kind, name, cloudID, outPath, existing)
	if err != nil {
		fatal("adopt failed: %v", err)
	}

	fmt.Printf("Adopted %s/%s (%s)!\n", res.Kind, res.Name, cloudID)
	fmt.Printf(" - Manifest written to %s\n", outFile)
	fmt.Printf(" - Audit migration %s recorded in %s\n", prefix, eng.BackendLocation())
}

func printUsage() {
	fmt.Println(`Karnadhar (kd) - Opinionated YAML Iac with ORM-style CSV migration.

Usage:
  karnadhar <command>

Commands:
  adopt    Import an existing AWS resource into *.kd.yaml and state ledger
  plan     Preview Infrastructure changes against live AWS
  migrate  Apply changes and record timestamped CSV migrations
  status   Show applied migration history from migrations/applied.csv
  destroy  Tear down resources defined in *.kd.yaml
  version  Print karnadhar version`)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "Error:"+format+"\n", args...)
	os.Exit(1)
}
