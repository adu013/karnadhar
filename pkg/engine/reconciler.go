package engine

import (
	"context"
	"fmt"
	"os/user"
	"time"

	"github.com/adu013/karnadhar/pkg/manifest"
	"github.com/adu013/karnadhar/pkg/migration"
)

type Action string

const (
	ActionCreate  Action = "CREATE"
	ActionUpdate  Action = "UPDATE"
	ActionReplace Action = "REPLACE"
	ActionDelete  Action = "DELETE"
	ActionAdopt   Action = "ADOPT"
	ActionNoop    Action = "NOOP"
)

type DriftStatus string

const (
	DriftInSync   DriftStatus = "IN_SYNC"
	DriftModified DriftStatus = "DRIFTED"
	DriftMissing  DriftStatus = "MISSING"
	DriftOrphaned DriftStatus = "ORPHANED"
)

type DriftItem struct {
	Kind    string
	Name    string
	CloudID string
	Status  DriftStatus
	Details string
}

type Diff struct {
	Action  Action
	Summary string
}

// Reconciler is implemented by every cloud resource provider (e.g., S3Bucket, VPC, Subnet).
type Reconciler interface {
	Kind() string
	Plan(ctx context.Context, res manifest.ResourceManifest) (Diff, error)
	Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error)
	Destroy(ctx context.Context, res manifest.ResourceManifest) error
}

// Adopter is optionally implemented by providers that can import existing live cloud resources.
type Adopter interface {
	Adopt(ctx context.Context, name, cloudID string) (manifest.ResourceManifest, map[string]string, error)
}

type PlanItem struct {
	Resource manifest.ResourceManifest
	Diff     Diff
}

type Engine struct {
	reconcilers map[string]Reconciler
	migrations  *migration.Manager
}

func New(store migration.Store) *Engine {
	return &Engine{
		reconcilers: make(map[string]Reconciler),
		migrations:  migration.NewManager(store),
	}
}

func (e *Engine) BackendLocation() string {
	return e.migrations.Location()
}

func (e *Engine) Register(r Reconciler) {
	e.reconcilers[r.Kind()] = r
}

// TopoSort orders resources so dependencies are applied before dependents.
func TopoSort(resources []manifest.ResourceManifest) ([]manifest.ResourceManifest, error) {
	byID := make(map[string]manifest.ResourceManifest, len(resources))
	for _, r := range resources {
		byID[r.ID()] = r
	}

	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(resources))
	var ordered []manifest.ResourceManifest

	var visit func(id string) error
	visit = func(id string) error {
		if state[id] == visiting {
			return fmt.Errorf("circular dependency detected involving %s", id)
		}
		if state[id] == visited {
			return nil
		}
		res, ok := byID[id]
		if !ok {
			return fmt.Errorf("missing referenced resource %s", id)
		}
		state[id] = visiting
		for _, dep := range res.Dependencies() {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[id] = visited
		ordered = append(ordered, res)
		return nil
	}

	for _, r := range resources {
		if err := visit(r.ID()); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}

// Plan diffs all resources against live cloud state without mutating anything.
func (e *Engine) Plan(ctx context.Context, resources []manifest.ResourceManifest) ([]PlanItem, error) {
	ordered, err := TopoSort(resources)
	if err != nil {
		return nil, err
	}

	stateMap, _ := e.migrations.LatestState(ctx)
	knownOutputs := stateOutputs(stateMap)

	var items []PlanItem
	for _, rawRes := range ordered {
		rec, ok := e.reconcilers[rawRes.Kind]
		if !ok {
			return nil, fmt.Errorf("unsupported resources kind %q", rawRes.Kind)
		}

		res := rawRes
		if len(rawRes.Dependencies()) > 0 {
			resolved, err := rawRes.ResolveRefs(knownOutputs)
			if err != nil {
				// Dependency hasn't been created/adopted yet; show a clean CREATE preview.
				items = append(items, PlanItem{
					Resource: rawRes,
					Diff: Diff{
						Action:  ActionCreate,
						Summary: fmt.Sprintf("Plan %s %q (pending dependency resolution)", rawRes.Kind, rawRes.Name),
					},
				})
				continue
			}
			res = resolved
		}

		diff, err := rec.Plan(ctx, res)
		if err != nil {
			return nil, fmt.Errorf("plan %s: %w", res.ID(), err)
		}
		items = append(items, PlanItem{Resource: res, Diff: diff})
	}
	return items, nil
}

// Drift compares declared *.kd.yaml manifest and the latest state snapshot against live cloud infrastructure.
func (e *Engine) Drift(ctx context.Context, resources []manifest.ResourceManifest) ([]DriftItem, error) {
	ordered, err := TopoSort(resources)
	if err != nil {
		return nil, err
	}

	stateMap, err := e.migrations.LatestState(ctx)
	if err != nil {
		return nil, err
	}
	knownOutputs := stateOutputs(stateMap)

	declared := make(map[string]bool, len(ordered))
	var report []DriftItem

	for _, rawRes := range ordered {
		declared[rawRes.ID()] = true
		rec, ok := e.reconcilers[rawRes.Kind]
		if !ok {
			return nil, fmt.Errorf("unsupported resource kind %q", rawRes.Kind)
		}

		cloudID := "-"
		if st, exists := stateMap[rawRes.ID()]; exists && st.CloudID != "" {
			cloudID = st.CloudID
		}

		res, err := rawRes.ResolveRefs(knownOutputs)
		if err != nil {
			report = append(report, DriftItem{
				Kind:    rawRes.Kind,
				Name:    rawRes.Name,
				CloudID: cloudID,
				Status:  DriftMissing,
				Details: "not yet applied (unresolved parent dependency)",
			})
			continue
		}

		diff, err := rec.Plan(ctx, res)
		if err != nil {
			return nil, fmt.Errorf("drift check %s: %w", res.ID(), err)
		}

		switch diff.Action {
		case ActionNoop:
			report = append(report, DriftItem{
				Kind:    res.Kind,
				Name:    res.Name,
				CloudID: cloudID,
				Status:  DriftInSync,
				Details: diff.Summary,
			})
		case ActionCreate:
			status := DriftMissing
			details := "not yet created in cloud"
			if cloudID != "-" {
				details = fmt.Sprintf("deleted out-of-bound in cloud (expected %s)", cloudID)
			}
			report = append(report, DriftItem{
				Kind:    res.Kind,
				Name:    res.Name,
				CloudID: cloudID,
				Status:  status,
				Details: details,
			})
		case ActionUpdate, ActionReplace:
			report = append(report, DriftItem{
				Kind:    res.Kind,
				Name:    res.Name,
				CloudID: cloudID,
				Status:  DriftModified,
				Details: diff.Summary,
			})
		}
	}

	// Surface resources tracked in state ledger that were removed from *.kd.yaml
	for id, st := range stateMap {
		if !declared[id] {
			report = append(report, DriftItem{
				Kind:    st.Kind,
				Name:    st.Name,
				CloudID: st.CloudID,
				Status:  DriftOrphaned,
				Details: "exists in state ledger but removed from *.kd.yaml",
			})
		}
	}

	return report, nil
}

func (e *Engine) MakeMigrations(ctx context.Context, resources []manifest.ResourceManifest) (string, []migration.PlanRow, error) {
	items, err := e.Plan(ctx, resources)
	if err != nil {
		return "", nil, err
	}

	var rows []migration.PlanRow
	for _, item := range items {
		if item.Diff.Action == ActionNoop {
			continue
		}
		rows = append(rows, migration.PlanRow{
			Action:  string(item.Diff.Action),
			Kind:    item.Resource.Kind,
			Name:    item.Resource.Name,
			Summary: item.Diff.Summary,
		})
	}
	if len(rows) == 0 {
		return "", nil, nil
	}

	prefix := e.migrations.NextPrefix()
	if err := e.migrations.WritePlan(ctx, prefix, rows); err != nil {
		return "", nil, err
	}
	return prefix, rows, nil
}

func verifyPendingPlan(liveItems []PlanItem, pending []migration.PlanRow) error {
	var liveRows []migration.PlanRow
	for _, item := range liveItems {
		if item.Diff.Action == ActionNoop {
			continue
		}
		liveRows = append(liveRows, migration.PlanRow{
			Action: string(item.Diff.Action),
			Kind:   item.Resource.Kind,
			Name:   item.Resource.Name,
		})
	}
	if len(liveRows) != len(pending) {
		return fmt.Errorf(
			"pending migration plan is stale (expected %d changes live plan has %d); re-run 'karnadhar makemigrations'",
			len(pending), len(liveRows),
		)
	}
	for i := range pending {
		if liveRows[i].Action != pending[i].Action || liveRows[i].Kind != pending[i].Kind || liveRows[i].Name != pending[i].Name {
			return fmt.Errorf(
				"pending migration plan mismatch at %s/%s (planned %s, live %s); re-run 'karnadhar migrations'",
				pending[i].Kind, pending[i].Name, pending[i].Action, liveRows[i].Action,
			)
		}
	}
	return nil
}

// Migrate reconciles live infrastructure and writes <UTC>-update.csv, <UTC>-state.csv, and applied.csv.
func (e *Engine) Migrate(ctx context.Context, resources []manifest.ResourceManifest) (string, []migration.UpdateRecord, error) {
	ordered, err := TopoSort(resources)
	if err != nil {
		return "", nil, err
	}

	actor := currentActor()
	if err := e.migrations.Lock(ctx, actor, "migrate"); err != nil {
		return "", nil, err
	}
	defer func() {
		_ = e.migrations.Unlock(context.Background())
	}()

	pendingPrefix, pendingRows, err := e.migrations.LatestPendingPlan(ctx)
	if err != nil {
		return "", nil, err
	}
	if len(pendingRows) > 0 {
		livePlan, err := e.Plan(ctx, resources)
		if err != nil {
			return "", nil, err
		}
		if err := verifyPendingPlan(livePlan, pendingRows); err != nil {
			return "", nil, err
		}
		fmt.Printf("Applying reviewed migration %s (%d planned change(s))...\n", pendingPrefix, len(pendingRows))
	}

	stateMap, err := e.migrations.LatestState(ctx)
	if err != nil {
		return "", nil, err
	}

	outputs := make(map[string]map[string]string)
	var updates []migration.UpdateRecord

	for _, rawRes := range ordered {
		rec, ok := e.reconcilers[rawRes.Kind]
		if !ok {
			return "", nil, fmt.Errorf("unsupported resources kind %q", rawRes.Kind)
		}

		res, err := rawRes.ResolveRefs(outputs)
		if err != nil {
			return "", nil, err
		}

		diff, err := rec.Plan(ctx, res)
		if err != nil {
			return "", nil, fmt.Errorf("plan %s: %w", res.ID(), err)
		}

		resOut, err := rec.Apply(ctx, res)
		if err != nil {
			return "", nil, fmt.Errorf("apply %s: %w", res.ID(), err)
		}
		outputs[res.ID()] = resOut

		now := time.Now().UTC().Format(time.RFC3339)
		cloudID := resOut["id"]

		if diff.Action != ActionNoop {
			updates = append(updates, migration.UpdateRecord{
				Timestamp: now,
				Actor:     actor,
				Action:    string(diff.Action),
				Kind:      res.Kind,
				Name:      res.Name,
				CloudID:   cloudID,
				Details:   res.SpecSummary(),
			})
		}

		stateMap[res.ID()] = migration.StateRecord{
			Kind:        res.Kind,
			Name:        res.Name,
			CloudID:     cloudID,
			SpecSummary: res.SpecSummary(),
			UpdatedAt:   now,
		}
	}

	if len(updates) == 0 {
		return "", nil, nil
	}

	states := make([]migration.StateRecord, 0, len(stateMap))
	for _, s := range stateMap {
		states = append(states, s)
	}

	prefix, err := e.migrations.WriteMigrationWithPrefix(ctx, pendingPrefix, updates, states)
	if err != nil {
		return "", nil, err
	}
	if err := e.migrations.RecordApplied(ctx, prefix, actor); err != nil {
		return "", nil, err
	}
	return prefix, updates, nil
}

// Adopt inspects an existing live cloud resource, tags it for Karnadhar management,
// appends its declarative YAML to outFile, and records an ADOPT entry in the state ledger.
func (e *Engine) Adopt(ctx context.Context, kind, name, cloudID, outFile string, existing []manifest.ResourceManifest) (string, manifest.ResourceManifest, error) {
	rec, ok := e.reconcilers[kind]
	if !ok {
		return "", manifest.ResourceManifest{}, fmt.Errorf("unsupported resource kind %q", kind)
	}

	adopter, ok := rec.(Adopter)
	if !ok {
		return "", manifest.ResourceManifest{}, fmt.Errorf("resources kind %q does not support adopt yet (supported: S3Bucket, VPC, Subnet)", kind)
	}

	targetID := kind + "/" + name
	for _, r := range existing {
		if r.ID() == targetID {
			return "", manifest.ResourceManifest{}, fmt.Errorf("resource %s already exists in local *.kd.yaml manifest", targetID)
		}
	}

	actor := currentActor()
	if err := e.migrations.Lock(ctx, actor, "adopt"); err != nil {
		return "", manifest.ResourceManifest{}, err
	}
	defer func() {
		_ = e.migrations.Unlock(context.Background())
	}()

	stateMap, err := e.migrations.LatestState(ctx)
	if err != nil {
		return "", manifest.ResourceManifest{}, err
	}
	if _, exists := stateMap[targetID]; exists {
		return "", manifest.ResourceManifest{}, fmt.Errorf("resource %s is already tracked in state ledger", targetID)
	}

	res, outputs, err := adopter.Adopt(ctx, name, cloudID)
	if err != nil {
		return "", manifest.ResourceManifest{}, fmt.Errorf("adopt %s (%s): %w", targetID, cloudID, err)
	}

	if err := manifest.AppendManifest(outFile, res); err != nil {
		return "", manifest.ResourceManifest{}, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	resolvedID := outputs["id"]
	if resolvedID == "" {
		resolvedID = cloudID
	}

	updates := []migration.UpdateRecord{
		{
			Timestamp: now,
			Actor:     actor,
			Kind:      res.Kind,
			Name:      res.Name,
			CloudID:   resolvedID,
			Details:   res.SpecSummary(),
		},
	}

	stateMap[res.ID()] = migration.StateRecord{
		Kind:        res.Kind,
		Name:        res.Name,
		CloudID:     resolvedID,
		SpecSummary: res.SpecSummary(),
		UpdatedAt:   now,
	}

	states := make([]migration.StateRecord, 0, len(stateMap))
	for _, s := range stateMap {
		states = append(states, s)
	}

	prefix, err := e.migrations.WriteMigration(ctx, updates, states)
	if err != nil {
		return "", manifest.ResourceManifest{}, err
	}

	return prefix, res, nil
}

// stateOutputs converts LatestState records into a lookup map for resolving ${Kind.name.id} during Plan/Drift.
func stateOutputs(stateMap map[string]migration.StateRecord) map[string]map[string]string {
	out := make(map[string]map[string]string, len(stateMap))
	for id, rec := range stateMap {
		if rec.CloudID != "" {
			out[id] = map[string]string{
				"id": rec.CloudID,
			}
		}
	}
	return out
}

func currentActor() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

func (e *Engine) LookupReconciler(kind string) (Reconciler, bool) {
	r, ok := e.reconcilers[kind]
	return r, ok
}

func (e *Engine) RegisteredKinds() []string {
	kinds := make([]string, 0, len(e.reconcilers))
	for k := range e.reconcilers {
		kinds = append(kinds, k)
	}
	return kinds
}
