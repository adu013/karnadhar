package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LockInfo stores metadata inside the .lock object for clear contention diagnostics.
type LockInfo struct {
	Actor      string `json:"actor"`
	Hostname   string `json:"hostname"`
	PID        int    `json:"pid"`
	Operation  string `json:"operation"`
	AcquiredAt string `json:"acquired_at"`
}

// Store abstracts persistence and locking for CSV audit logs.
type Store interface {
	Location() string
	ReadFile(ctx context.Context, name string) ([]byte, error)
	WriteFile(ctx context.Context, name string, data []byte) error
	ListFiles(ctx context.Context, suffix string) ([]string, error)
	AcquireLock(ctx context.Context, info LockInfo) error
	ReleaseLock(ctx context.Context) error
}

// =============================================================================
// LocalStore (local migrations/ directory)
// =============================================================================

type LocalStore struct {
	Dir string
}

func NewLocalStore(dir string) *LocalStore {
	return &LocalStore{Dir: dir}
}

func (s *LocalStore) Location() string {
	return s.Dir
}

func (s *LocalStore) ReadFile(_ context.Context, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, name))
	if os.IsNotExist(err) {
		return nil, os.ErrNotExist
	}
	return data, err
}

func (s *LocalStore) WriteFile(_ context.Context, name string, data []byte) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Dir, name), data, 0o644)
}

func (s *LocalStore) ListFiles(_ context.Context, suffix string) ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *LocalStore) AcquireLock(_ context.Context, info LockInfo) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(s.Dir, ".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			existing, _ := os.ReadFile(lockPath)
			return fmt.Errorf("state lock already held at %s (%s)", s.Dir, strings.TrimSpace(string(existing)))
		}
		return err
	}
	defer f.Close()
	if info.AcquiredAt == "" {
		info.AcquiredAt = time.Now().UTC().Format(time.RFC3339)
	}
	payload, _ := json.Marshal(info)
	_, err = f.Write(payload)
	return err
}

func (s *LocalStore) ReleaseLock(_ context.Context) error {
	err := os.Remove(filepath.Join(s.Dir, ".lock"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (m Manager) LatestPendingPlan(ctx context.Context) (string, []PlanRow, error) {
	planFiles, err := m.store.ListFiles(ctx, "-plan.csv")
	if err != nil {
		return "", nil, err
	}
	if len(planFiles) == 0 {
		return "", nil, nil
	}

	applied, err := m.ListApplied(ctx)
	if err != nil {
		return "", nil, err
	}
	appliedSet := make(map[string]bool, len(applied))
	for _, rec := range applied {
		appliedSet[rec.Version] = true
	}

	for i := len(planFiles) - 1; i >= 0; i-- {
		prefix := strings.TrimSuffix(planFiles[i], "-plan.csv")
		if !appliedSet[prefix] {
			rows, err := ReadPlanCSV(ctx, m.store, prefix)
			if err != nil {
				return "", nil, err
			}
			return prefix, rows, nil
		}
	}
	return "", nil, nil
}
