package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ProjectConfig holds optinal settings from config.yaml
type ProjectConfig struct {
	Project     string `yaml:"project"`
	Environment string `yaml:"environment"`
	Provider    string `yaml:"provider"`
	Region      string `yaml:"region"`
	Backend     string `yaml:"backend"`
	StateBucket string `yaml:"stateBucket"`
}

// LifecycleConfig holds resource Lifecycle policies (e.g., preventDestroy)
type LifecycleConfig struct {
	PreventDestroy bool `yaml:"preventDestroy,omitempty"`
}

// ResourceManifest represents a single resource block inside a .kd.yaml file.
type ResourceManifest struct {
	Kind      string          `yaml:"kind"`
	Name      string          `yaml:"name"`
	Lifecycle LifecycleConfig `yaml:"lifecycle,omitempty"`
	Spec      map[string]any  `yaml:"spec"`
}

func (r ResourceManifest) ID() string {
	return r.Kind + "/" + r.Name
}

func (r ResourceManifest) GetString(key, def string) string {
	if r.Spec == nil {
		return def
	}
	v, ok := r.Spec[key]
	if !ok || v == nil {
		return def
	}
	return fmt.Sprintf("%v", v)
}

func (r ResourceManifest) GetBool(key string, def bool) bool {
	if r.Spec == nil {
		return def
	}
	v, ok := r.Spec[key]
	if !ok || v == nil {
		return def
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		b, err := strconv.ParseBool(val)
		if err == nil {
			return b
		}
	}
	return def
}

func (r ResourceManifest) GetInt(key string, def int) int {
	if r.Spec == nil {
		return def
	}
	v, ok := r.Spec[key]
	if !ok || v == nil {
		return def
	}
	switch val := v.(type) {
	case int:
		return val
	case int64:
		return int(val)
	case float64:
		return int(val)
	case string:
		i, err := strconv.Atoi(val)
		if err == nil {
			return i
		}
	}
	return def
}

// SpecSummary returns a compact, deterministic key=value string for CSV state logs.
func (r ResourceManifest) SpecSummary() string {
	if len(r.Spec) == 0 {
		return ""
	}
	keys := make([]string, 0, len(r.Spec))
	for k := range r.Spec {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, r.Spec[k]))
	}
	return strings.Join(parts, ";")
}

var refPattern = regexp.MustCompile(`\$\{([A-Za-z0-9_]+)\.([A-Za-z0-9_-]+)\.([A-Za-z0-9_]+)\}`)

func collectDeps(v any, seen map[string]bool) {
	switch val := v.(type) {
	case string:
		for _, m := range refPattern.FindAllStringSubmatch(val, -1) {
			if len(m) == 4 {
				seen[m[1]+"/"+m[2]] = true
			}
		}
	case []any:
		for _, item := range val {
			collectDeps(item, seen)
		}
	case map[string]any:
		for _, item := range val {
			collectDeps(item, seen)
		}
	}
}

// Dependencies spans spec values (including list and nested maps)
// for ${Kind.name.field} references.
func (r ResourceManifest) Dependencies() []string {
	seen := make(map[string]bool)
	for _, v := range r.Spec {
		collectDeps(v, seen)
	}
	deps := make([]string, 0, len(seen))
	for d := range seen {
		deps = append(deps, d)
	}
	sort.Strings(deps)
	return deps
}

func resolveNode(v any, ownerID string, outputs map[string]map[string]string) (any, error) {
	switch val := v.(type) {
	case string:
		var resolveErr error
		resolved := refPattern.ReplaceAllStringFunc(val, func(match string) string {
			m := refPattern.FindStringSubmatch(match)
			resID := m[1] + "/" + m[2]
			field := m[3]
			resOut, exists := outputs[resID]
			if !exists {
				resolveErr = fmt.Errorf("unresolved dependency %s referenced by %s", resID, ownerID)
				return match
			}
			outVal, hasField := resOut[field]
			if !hasField {
				resolveErr = fmt.Errorf("resource %s has no output field %q (referenced by %s)", resID, field, ownerID)
				return match
			}
			return outVal
		})
		if resolveErr != nil {
			return nil, resolveErr
		}
		return resolved, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			resolved, err := resolveNode(item, ownerID, outputs)
			if err != nil {
				return nil, err
			}
			out[i] = resolved
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			resolved, err := resolveNode(item, ownerID, outputs)
			if err != nil {
				return nil, err
			}
			out[k] = resolved
		}
		return out, nil
	default:
		return v, nil
	}
}

// ResolveRefs replaces ${Kind.name.field} placeholders with live outputs from prior resources.
func (r ResourceManifest) ResolveRefs(outputs map[string]map[string]string) (ResourceManifest, error) {
	resolvedSpec, err := resolveNode(r.Spec, r.ID(), outputs)
	if err != nil {
		return ResourceManifest{}, err
	}
	specMap, _ := resolvedSpec.(map[string]any)
	return ResourceManifest{
		Kind:      r.Kind,
		Name:      r.Name,
		Lifecycle: r.Lifecycle,
		Spec:      specMap,
	}, nil
}

// LoadConfig reads config.yaml from dir if it exists.
func LoadConfig(dir string) (ProjectConfig, error) {
	cfg := ProjectConfig{
		Project:     filepath.Base(dir),
		Environment: "default",
		Provider:    "aws",
		Region:      "us-east-1",
		Backend:     "s3",
	}
	path := filepath.Join(dir, "config.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read config.yaml: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config.yaml: %w", err)
	}
	if cfg.Provider == "" {
		cfg.Provider = "aws"
	}
	if cfg.Project == "" {
		cfg.Project = filepath.Base(dir)
	}
	if cfg.Environment == "" {
		cfg.Environment = "default"
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Backend == "" {
		cfg.Backend = "s3"
	}
	return cfg, nil
}

// LoadDir loads and parse all *.kd.yaml files in dir (supports multi-document --- YAML).
func LoadDir(dir string) ([]ResourceManifest, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.kd.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)

	var resources []ResourceManifest
	seen := make(map[string]bool)

	for _, file := range matches {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var res ResourceManifest
			err := dec.Decode(&res)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", filepath.Base(file), err)
			}
			if res.Kind == "" && res.Name == "" {
				continue // empty YAML document
			}
			if res.Kind == "" || res.Name == "" {
				return nil, fmt.Errorf("invalid resources in %s: both kind and names are required", filepath.Base(file))
			}
			if seen[res.ID()] {
				return nil, fmt.Errorf("duplicate resource %s in %s", res.ID(), filepath.Base(file))
			}
			seen[res.ID()] = true
			resources = append(resources, res)
		}
	}
	return resources, nil
}

// AppendManifest serializes a ResourceManifest to YAML and appends it to filePath
// (inserting a --- document seperator if the file is non-empty)
func AppendManifest(filePath string, res ResourceManifest) error {
	out, err := yaml.Marshal(res)
	if err != nil {
		return fmt.Errorf("marshal manifest %s: %w", res.ID(), err)
	}

	existing, err := os.ReadFile(filePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", filePath, err)
	}

	var buf bytes.Buffer
	trimmed := bytes.TrimSpace(existing)
	if len(trimmed) > 0 {
		buf.Write(trimmed)
		buf.WriteString("\n---\n")
	}
	buf.Write(out)

	return os.WriteFile(filePath, buf.Bytes(), 0o644)
}
