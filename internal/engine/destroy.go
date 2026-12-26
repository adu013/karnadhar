package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/adu013/karnadhar/internal/manifest"
	"github.com/adu013/karnadhar/internal/migration"
)

const (
	ActionProtected Action = "PROTECTED"
)

// computeProtectedSet finds every resource with lifecycle.preventDestroy=true
// plus all of its transitive upstreamdependencies in the DAG so teardown
// never fails trying to delete a VPC, Subnet, or SecurityGroup still needed by a protected resource.
func computeProtectedSet(ordered []manifest.ResourceManifest) map[string]string {
	byID := make(map[string]manifest.ResourceManifest, len(ordered))
	for _, r := range ordered {
		byID[r.ID()] = r
	}

	protected := make(map[string]string)

	var markAncestors func(id, reason string)
	markAncestors = func(id, reason string) {
		if _, already := protected[id]; already {
			return
		}
		protected[id] = reason
		res, ok := byID[id]
		if !ok {
			return
		}
		for _, dep := range res.Dependencies() {
			markAncestors(dep, fmt.Sprintf("required by protected resources %s", id))
		}
	}

	for _, r := range ordered {
		if r.Lifecycle.PreventDestroy {
			markAncestors(r.ID(), "lifecycle.preventDestroy=true")
		}
	}
	return protected
}

// Destroy deleted unprotected resources in reverse dependency order, skips any resource
// marked lifecyle.preventDestroy=true (along with its required parent dependencies),
// and logs DELETE / PROTECTED rows in migrations/.
func (e *Engine) Destroy(ctx context.Context, resources []manifest.ResourceManifest) (string, []migration.UpdateRecord, error) {
	ordered, err := TopoSort(resources)
	if err != nil {
		return "", nil, err
	}

	protected := computeProtectedSet(ordered)

	actor := currentActor()
	if err := e.migrations.Lock(ctx, actor, "destory"); err != nil {
		return "", nil, err
	}

	defer func() {
		_ = e.migrations.Unlock(context.Background())
	}()

	stateMap, err := e.migrations.LatestState(ctx)
	if err != nil {
		return "", nil, err
	}

	var updates []migration.UpdateRecord

	// Reverse order so dependents (e.g., ECSService, Subnet) are destroyed before parents (e.g., VPC)
	for i := len(ordered) - 1; i >= 0; i-- {
		res := ordered[i]
		rec, ok := e.reconcilers[res.Kind]
		if !ok {
			return "", nil, fmt.Errorf("unsupported resource kind %q", res.Kind)
		}

		cloudID := res.Name
		if prev, exists := stateMap[res.ID()]; exists && prev.CloudID != "" {
			cloudID = prev.CloudID
		}

		if reason, isProtected := protected[res.ID()]; isProtected {
			updates = append(updates, migration.UpdateRecord{
				Timestamp: time.Now().UTC().Format(time.RFC3339),
				Actor:     actor,
				Action:    string(ActionProtected),
				Kind:      res.Kind,
				Name:      res.Name,
				CloudID:   cloudID,
				Details:   fmt.Sprintf("skipped destroy (%s)", reason),
			})
			continue
		}

		if err := rec.Destroy(ctx, res); err != nil {
			return "", nil, fmt.Errorf("destroy %s: %w", res.ID(), err)
		}

		delete(stateMap, res.ID())

		updates = append(updates, migration.UpdateRecord{
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Actor:     actor,
			Action:    string(ActionDelete),
			Kind:      res.Kind,
			Name:      res.Name,
			CloudID:   cloudID,
			Details:   "destroyed",
		})
	}

	if len(updates) == 0 {
		return "", nil, nil
	}

	states := make([]migration.StateRecord, 0, len(stateMap))
	for _, s := range stateMap {
		states = append(states, s)
	}

	prefix, err := e.migrations.WriteMigration(ctx, updates, states)
	if err != nil {
		return "", nil, err
	}
	if err := e.migrations.RecordApplied(ctx, prefix, actor); err != nil {
		return "", nil, err
	}
	return prefix, updates, nil
}
