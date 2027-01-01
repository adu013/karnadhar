// Command karnadhar (kd) is a declarative YAML Infrastructure-as-Code CLI
// with live cloud reconciliation, topological DAG dependency resolution,
// zero-config S3 distributed state locking, and CSV audit migrations.
//
// Usage:
//
//	karnadhar <command> [flags]
//
// Commands:
//
//	  init       Scaffold a new Karnadhar project (config.yaml, stack.kd.yaml(*optional), .gitignore)
//			adopt           Import an existing AWS resource into *.kd.yaml and state ledger
//			plan            Preview infrastructure changes against live AWS
//			migrate         Apply changes and record timestamped CSV migrations
//		    makemigrations  Generate a reviewed <UTC-plan.csv> migration file without mutating state
//			status          Show applied migration history from migrations/applied.csv
//			drift           Compare declared manifests and state ledger against live cloud state
//			destroy         Tear down resources defined in *.kd.yaml
//			unlock          Force-release a stale state lock (.lock)
//			version         Print karnadhar version
//
// Flags:
//
//	--local  Use local ./migrations/ directory instead of zero-config S3 backend
//	--live   Query live cloud state during status checks
//
// See https://github.com/adu013/karnadhar for quickstart guides and manifests.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/adu013/karnadhar/internal/plugin"
	"github.com/adu013/karnadhar/internal/scaffold"
	"github.com/adu013/karnadhar/pkg/engine"
	"github.com/adu013/karnadhar/pkg/manifest"
	"github.com/adu013/karnadhar/pkg/migration"
	"github.com/adu013/karnadhar/pkg/sdk"
)

// version holds the current release version of the Karnadhar CLI.
// Bump this value (or override via -ldflags "-X main.version=...") before tagging a release.
const version = "v1.0.0-rc.1"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	// CMD: `karnadhar version` OR `karnadhar --version` OR `karnadhar -v`
	cmd := os.Args[1]
	if cmd == "version" || cmd == "--version" || cmd == "-v" {
		fmt.Printf("kd version %s\n", version)
		return
	}

	// CMD: `karnadhar help` OR `karnadhar --help` OR karnadhar -h`
	if cmd == "help" || cmd == "--help" || cmd == "-h" {
		printUsage()
		return
	}

	// CMD `karnadhar init`
	if cmd == "init" {
		runInit()
		return
	}

	// CMD `karnadhar plugin install aws` OR `karnadhar plugin list`
	if cmd == "plugin" {
		runPlugin()
		return
	}

	localMode := false
	liveMode := false
	for _, arg := range os.Args[2:] {
		switch arg {
		case "--local":
			localMode = true
		case "--live":
			liveMode = true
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
	if localMode {
		projCfg.Backend = "local"
	}

	var (
		store migration.Store
		eng   *engine.Engine
	)

	binPath, err := plugin.Resolve(workDir, projCfg.Provider)
	if err != nil {
		fatal("%v", err)
	}

	client, store, eng, err := sdk.DialPlugin(binPath, workDir, projCfg)
	if err != nil {
		fatal("start provider %q: %v", projCfg.Provider, err)
	}
	defer client.Close()

	// `karnadhar status` works offline without calling the AWS APIs
	if cmd == "status" && !liveMode {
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

	switch cmd {
	case "adopt":
		runAdopt(ctx, eng, workDir, resources)
	case "plan":
		runPlan(ctx, eng, resources)
	case "makemigrations":
		runMakeMigrations(ctx, eng, resources)
	case "migrate":
		runMigrate(ctx, eng, resources)
	case "drift", "status":
		runDrift(ctx, eng, resources)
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
		fatal("plan failed: %v", err)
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

func runDrift(ctx context.Context, eng *engine.Engine, resources []manifest.ResourceManifest) {
	items, err := eng.Drift(ctx, resources)
	if err != nil {
		fatal("drift check failed: %v", err)
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "RESOURCES\tCLOUD ID\tSTATUS\tDETAILS")

	drifted := 0
	for _, item := range items {
		if item.Status != engine.DriftInSync {
			drifted++
		}
		fmt.Fprintf(w, "%s/%s\t%s\t%s\t%s\n", item.Kind, item.Name, item.CloudID, item.Status, item.Details)
	}
	w.Flush()

	if drifted > 0 {
		fmt.Printf("\n Drift detected: %d of %d resource(s) out of sync.\n", drifted, len(items))
		os.Exit(2)
	}
	fmt.Printf("\nAll %d resources(s) are IN_SYNC with live cloud state.\n", len(items))
}

func printUsage() {
	fmt.Println(`Karnadhar (kd) - Opinionated YAML Iac with ORM-style CSV migration.

Usage:
  karnadhar <command>

Commands:
  adopt           Import an existing AWS resource into *.kd.yaml and state ledger
  plan            Preview Infrastructure changes against live AWS
  makemigrations  Generate a reviewed <UTC-plan.csv> migration file without mutating state
  migrate         Apply changes and record timestamped CSV migrations
  status          Show applied migration history from migrations/applied.csv
  drift           Compare declared manifests and state ledger against live cloud state
  destroy         Tear down resources defined in *.kd.yaml
  unlock          Force-release a stale state lock (.lock)
  version         Print karnadhar version

Flags:
  --local  Use local ./migrations/directory instead of zero-config S3 backend
  --live   Query live cloud state during status checks`)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "Error:"+format+"\n", args...)
	os.Exit(1)
}

func runInit() {
	var opts scaffold.InitOptions
	args := os.Args[2:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--local":
			opts.Backend = "local"
		case "--force", "-f":
			opts.Force = true
		case "--cursor":
			opts.Cursor = true
		case "--project":
			if i+1 >= len(args) {
				fatal("--project requires a value")
			}
			opts.Project = args[i+1]
			i++
		case "--env":
			if i+1 >= len(args) {
				fatal("--env requires a value")
			}
			opts.Environment = args[i+1]
			i++
		case "--region":
			if i+1 >= len(args) {
				fatal("--region requires a value")
			}
			opts.Region = args[i+1]
			i++
		case "--template", "-t":
			if i+1 >= len(args) {
				fatal("--template requires a value")
			}
			opts.Template = args[i+1]
			i++
		default:
			fatal("unknown init flag: %s", args[i])
		}
	}

	if err := scaffold.Run(opts); err != nil {
		fatal("init failed: %v", err)
	}
}

func runMakeMigrations(ctx context.Context, eng *engine.Engine, resources []manifest.ResourceManifest) {
	prefix, rows, err := eng.MakeMigrations(ctx, resources)
	if err != nil {
		fatal("makemigrations failed: %v", err)
	}
	if len(rows) == 0 {
		fmt.Println("No changes detected. Infrastructure is up to date.")
		return
	}

	loc := eng.BackendLocation()
	if !strings.HasSuffix(loc, "/") {
		loc += "/"
	}

	fmt.Printf("Migrations for '%s':\n", prefix)
	fmt.Printf("  %s%s-plan.csv\n", loc, prefix)
	for _, r := range rows {
		fmt.Printf("  - [%s] %s/%s: %s\n", r.Action, r.Kind, r.Name, r.Summary)
	}
	fmt.Println("\nReview the migration plan above, then run `karnadhar migrate` to apply.")
}
