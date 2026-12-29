package sdk

import (
	"context"

	"github.com/adu013/karnadhar/pkg/engine"
	"github.com/adu013/karnadhar/pkg/manifest"
	"github.com/adu013/karnadhar/pkg/migration"
)

type Action = engine.Action

const (
	ActionCreate  Action = engine.ActionCreate
	ActionUpdate  Action = engine.ActionUpdate
	ActionReplace Action = engine.ActionReplace
	ActionDelete  Action = engine.ActionDelete
	ActionAdopt   Action = engine.ActionAdopt
	ActionNoop    Action = engine.ActionNoop
)

type Diff = engine.Diff
type Reconciler = engine.Reconciler
type Adopter = engine.Adopter
type Engine = engine.Engine
type ResourceManifest = manifest.ResourceManifest
type ProjectConfig = manifest.ProjectConfig
type Store = migration.Store
type LockInfo = migration.LockInfo

type ProviderSetupFunc func(ctx context.Context, workDir string, cfg ProjectConfig) (Store, *Engine, error)
