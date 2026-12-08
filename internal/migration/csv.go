package migration

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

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
	Dir string // e.g., "migrations"
}

func NewManager(dir string) *Manager {
	return &Manager{Dir: dir}
}

// Nextprefix generates a sortable UTC timestamp prefix (YYYYMMDDHHMMSS).
func (m *Manager) NextPrefix() (string, error) {
	if err := os.MkdirAll(m.Dir, 0o755); err != nil {
		return "", err
	}
	return time.Now().UTC().Format("20060102150405"), nil
}

// WriteMigration writes <YYYYMMDDHHMMSS>-update.csv and <YYYYMMDDHHMMSS>-state.csv
func (m *Manager) WriteMigration(updates []UpdateRecord, states []StateRecord) (string, error) {
	if len(updates) == 0 {
		return "", nil // Skip writing empty migrations on no-ops runs
	}

	prefix, err := m.NextPrefix()
	if err != nil {
		return "", err
	}

	updatePath := filepath.Join(m.Dir, fmt.Sprintf("%s-update.csv", prefix))
	statePath := filepath.Join(m.Dir, fmt.Sprintf("%s-state.csv", prefix))

	if err := writeUpdateCSV(updatePath, updates); err != nil {
		return "", err
	}

	if err := writeStateCSV(statePath, states); err != nil {
		return "", err
	}
	return prefix, nil
}

// LatestState loads the most recent *-state.csv so unchanged resources carry forward
func (m *Manager) LatestState() (map[string]StateRecord, error) {
	result := make(map[string]StateRecord)
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return nil, err
	}

	var stateFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), "-state.csv") {
			stateFiles = append(stateFiles, e.Name())
		}
	}
	if len(stateFiles) == 0 {
		return result, nil
	}

	sort.Strings(stateFiles)
	latestPath := filepath.Join(m.Dir, stateFiles[len(stateFiles)-1])

	f, err := os.Open(latestPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	rows, err := csv.NewReader(f).ReadAll()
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
func (m *Manager) RecordApplied(prefix, actor string) error {
	updatePath := filepath.Join(m.Dir, fmt.Sprintf("%s-update.csv", prefix))
	rawBytes, err := os.ReadFile(updatePath)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(rawBytes)
	checksum := "sha256" + hex.EncodeToString(sum[:])

	appliedPath := filepath.Join(m.Dir, "applied.csv")
	needsHeader := false
	if _, err := os.Stat(appliedPath); os.IsNotExist(err) {
		needsHeader = true
	}

	f, err := os.OpenFile(appliedPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	defer w.Flush()

	if needsHeader {
		if err := w.Write([]string{"version", "applied_at", "applied_by", "checksum", "status"}); err != nil {
			return err
		}
	}

	return w.Write([]string{
		prefix,
		time.Now().UTC().Format(time.RFC3339),
		actor,
		checksum,
		"APPLIED",
	})
}

// ListApplied reads migrations/applied.csv and returns all applied migration records
func (m *Manager) ListApplied() ([]AppliedRecord, error) {
	appliedPath := filepath.Join(m.Dir, "applied.csv")
	f, err := os.Open(appliedPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	rows, err := csv.NewReader(f).ReadAll()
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

func writeUpdateCSV(path string, records []UpdateRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	defer w.Flush()

	if err := w.Write([]string{"timestamp", "actor", "action", "kind", "name", "cloud_id", "details"}); err != nil {
		return err
	}
	for _, r := range records {
		ts := r.Timestamp
		if ts == "" {
			ts = time.Now().UTC().Format(time.RFC3339)
		}

		if err := w.Write([]string{ts, r.Actor, r.Action, r.Kind, r.Name, r.CloudID, r.Details}); err != nil {
			return err
		}
	}
	return w.Error()
}

func writeStateCSV(path string, records []StateRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	sort.Slice(records, func(i, j int) bool {
		if records[i].Kind == records[j].Kind {
			return records[i].Name < records[j].Name
		}
		return records[i].Kind < records[j].Kind
	})

	w := csv.NewWriter(f)
	defer w.Flush()

	if err := w.Write([]string{"kind", "name", "cloud_id", "spec_summary", "updated_at"}); err != nil {
		return err
	}
	for _, r := range records {
		if err := w.Write([]string{r.Kind, r.Name, r.CloudID, r.SpecSummary, r.UpdatedAt}); err != nil {
			return err
		}
	}
	return w.Error()
}
