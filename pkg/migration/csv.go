package migration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"
)

type PlanRow struct {
	Action  string
	Kind    string
	Name    string
	Summary string
}

type UpdateRecord struct {
	Timestamp string
	Actor     string
	Action    string
	Kind      string
	Name      string
	CloudID   string
	Details   string
}

type StateRecord struct {
	Kind        string
	Name        string
	CloudID     string
	SpecSummary string
	UpdatedAt   string
}

type AppliedRecord struct {
	Version   string
	AppliedAt string
	AppliedBy string
	Checksum  string
	Status    string
}

type Manager struct {
	store Store
}

func NewManager(store Store) *Manager {
	return &Manager{store: store}
}

func (m *Manager) Location() string {
	return m.store.Location()
}

func (m *Manager) Lock(ctx context.Context, actor, operation string) error {
	host, _ := os.Hostname()
	return m.store.AcquireLock(ctx, LockInfo{
		Actor:      actor,
		Hostname:   host,
		PID:        os.Getpid(),
		Operation:  operation,
		AcquiredAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func (m *Manager) Unlock(ctx context.Context) error {
	return m.store.ReleaseLock(ctx)
}

// Nextprefix generates a sortable UTC timestamp prefix (YYYYMMDDHHMMSS).
func (m *Manager) NextPrefix() string {
	return time.Now().UTC().Format("20060102150405")
}

// WriteMigration writes <YYYYMMDDHHMMSS>-update.csv and <YYYYMMDDHHMMSS>-state.csv
func (m *Manager) WriteMigration(ctx context.Context, updates []UpdateRecord, states []StateRecord) (string, error) {
	if len(updates) == 0 {
		return "", nil // Skip writing empty migrations on no-ops runs
	}

	prefix := m.NextPrefix()

	updateBytes, err := marshalUpdateCSV(updates)
	if err != nil {
		return "", err
	}

	stateBytes, err := marshalStateCSV(states)
	if err != nil {
		return "", err
	}

	if err := m.store.WriteFile(ctx, fmt.Sprintf("%s-update.csv", prefix), updateBytes); err != nil {
		return "", err
	}
	if err := m.store.WriteFile(ctx, fmt.Sprintf("%s-state.csv", prefix), stateBytes); err != nil {
		return "", err
	}
	return prefix, nil
}

func (m *Manager) WritePlan(ctx context.Context, prefix string, rows []PlanRow) error {
	return WritePlanCSV(ctx, m.store, prefix, rows)
}

func (m *Manager) WriteMigrationWithPrefix(ctx context.Context, prefix string, updates []UpdateRecord, states []StateRecord) (string, error) {
	if len(updates) == 0 {
		return "", nil
	}
	if prefix == "" {
		prefix = m.NextPrefix()
	}

	updateBytes, err := marshalUpdateCSV(updates)
	if err != nil {
		return "", err
	}

	stateBytes, err := marshalStateCSV(states)
	if err != nil {
		return "", err
	}

	if err := m.store.WriteFile(ctx, fmt.Sprintf("%s-update.csv", prefix), updateBytes); err != nil {
		return "", err
	}
	if err := m.store.WriteFile(ctx, fmt.Sprintf("%s-state.csv", prefix), stateBytes); err != nil {
		return "", err
	}
	return prefix, nil
}

// LatestState loads the most recent *-state.csv so unchanged resources carry forward.
func (m *Manager) LatestState(ctx context.Context) (map[string]StateRecord, error) {
	result := make(map[string]StateRecord)

	stateFiles, err := m.store.ListFiles(ctx, "-state.csv")
	if err != nil {
		return nil, err
	}
	if len(stateFiles) == 0 {
		return result, nil
	}

	latestName := stateFiles[len(stateFiles)-1]
	raw, err := m.store.ReadFile(ctx, latestName)
	if err != nil {
		return nil, err
	}

	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		return nil, err
	}

	for i, row := range rows {
		if i == 0 || len(row) < 5 {
			continue // skip header
		}

		key := row[0] + "/" + row[1] // Kind/Name
		result[key] = StateRecord{
			Kind:        row[0],
			Name:        row[1],
			CloudID:     row[2],
			SpecSummary: row[3],
			UpdatedAt:   row[4],
		}
	}
	return result, nil
}

// RecordApplied appends a new applied migration row to migrations/applied.csv
func (m *Manager) RecordApplied(ctx context.Context, prefix, actor string) error {
	updateName := fmt.Sprintf("%s-update.csv", prefix)
	rawUpdate, err := m.store.ReadFile(ctx, updateName)
	if err != nil {
		return err
	}

	sum := sha256.Sum256(rawUpdate)
	checksum := "sha256" + hex.EncodeToString(sum[:])

	existing, err := m.store.ReadFile(ctx, "applied.csv")
	needsHeader := false
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			needsHeader = true
			existing = nil
		} else {
			return err
		}
	}

	var buf bytes.Buffer
	if len(existing) > 0 {
		buf.Write(existing)
		if existing[len(existing)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}

	w := csv.NewWriter(&buf)
	if needsHeader {
		if err := w.Write([]string{"version", "applied_at", "applied_by", "checksum", "status"}); err != nil {
			return err
		}
	}
	if err := w.Write([]string{
		prefix,
		time.Now().UTC().Format(time.RFC3339),
		actor,
		checksum,
		"APPLIED",
	}); err != nil {
		return err
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}

	return m.store.WriteFile(ctx, "applied.csv", buf.Bytes())
}

// ListApplied reads migrations/applied.csv and returns all applied migration records
func (m *Manager) ListApplied(ctx context.Context) ([]AppliedRecord, error) {
	raw, err := m.store.ReadFile(ctx, "applied.csv")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		return nil, err
	}

	var out []AppliedRecord
	for i, row := range rows {
		if i == 0 || len(row) < 5 {
			continue
		}
		out = append(out, AppliedRecord{
			Version:   row[0],
			AppliedAt: row[1],
			AppliedBy: row[2],
			Checksum:  row[3],
			Status:    row[4],
		})
	}
	return out, nil
}

func marshalUpdateCSV(records []UpdateRecord) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write([]string{"timestamp", "actor", "action", "kind", "name", "cloud_id", "details"}); err != nil {
		return nil, err
	}
	for _, r := range records {
		ts := r.Timestamp
		if ts == "" {
			ts = time.Now().UTC().Format(time.RFC3339)
		}
		if err := w.Write([]string{ts, r.Actor, r.Action, r.Kind, r.Name, r.CloudID, r.Details}); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

func marshalStateCSV(records []StateRecord) ([]byte, error) {
	sort.Slice(records, func(i, j int) bool {
		if records[i].Kind == records[j].Kind {
			return records[i].Name < records[j].Name
		}
		return records[i].Kind < records[j].Kind
	})

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write([]string{"kind", "name", "cloud_id", "spec_summary", "updated_at"}); err != nil {
		return nil, err
	}
	for _, r := range records {
		if err := w.Write([]string{r.Kind, r.Name, r.CloudID, r.SpecSummary, r.UpdatedAt}); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

func WritePlanCSV(ctx context.Context, store Store, prefix string, rows []PlanRow) error {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"action", "kind", "name", "summary"})
	for _, r := range rows {
		_ = w.Write([]string{r.Action, r.Kind, r.Name, r.Summary})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return store.WriteFile(ctx, prefix+"-plan.csv", buf.Bytes())
}

func ReadPlanCSV(ctx context.Context, store Store, prefix string) ([]PlanRow, error) {
	raw, err := store.ReadFile(ctx, prefix+"-plan.csv")
	if err != nil {
		return nil, err
	}
	r := csv.NewReader(bytes.NewReader(raw))
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	var rows []PlanRow
	for i, rec := range records {
		if i == 0 || len(rec) < 4 {
			continue
		}
		rows = append(rows, PlanRow{
			Action:  rec[0],
			Kind:    rec[1],
			Name:    rec[2],
			Summary: rec[3],
		})
	}
	return rows, nil
}
