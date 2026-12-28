package scaffold

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type InitOptions struct {
	Dir         string
	Project     string
	Environment string
	Provider    string
	Region      string
	Backend     string
	Template    string
	Force       bool
	Cursor      bool
}

func Run(opts InitOptions) error {
	opts, err := resolveDefaults(opts)
	if err != nil {
		return err
	}
	if err := checkExistingFiles(opts.Dir, opts.Force); err != nil {
		return err
	}
	if err := writeProjectFiles(opts); err != nil {
		return err
	}
	printSummary(opts)
	return nil
}

func resolveDefaults(opts InitOptions) (InitOptions, error) {
	if opts.Dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return opts, err
		}
		opts.Dir = wd
	}
	if opts.Project == "" {
		opts.Project = strings.ToLower(filepath.Base(opts.Dir))
	}
	if opts.Environment == "" {
		opts.Environment = "dev"
	}
	if opts.Provider == "" {
		opts.Provider = "aws"
	}
	if opts.Region == "" {
		opts.Region = detectAWSRegion()
	}
	if opts.Backend == "" {
		opts.Backend = "s3"
	}
	if opts.Template == "" {
		opts.Template = "basic"
	}
	return opts, nil
}

func detectAWSRegion() string {
	for _, key := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return "us-west-1"
}

func checkExistingFiles(dir string, force bool) error {
	if force {
		return nil
	}
	for _, name := range []string{"config.yaml", "stack.kd.yaml", "AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return fmt.Errorf("%s already exists in %s (pass --force to overwrite)", name, dir)
		}
	}
	return nil
}

func writeProjectFiles(opts InitOptions) error {
	stackYAML, err := renderTemplate(opts)
	if err != nil {
		return err
	}
	agentDoc := renderAgentInstructions()
	files := map[string]string{
		"config.yaml": renderConfig(opts),
		".gitignore":  renderGitignore(),
		"AGENTS.md":   agentDoc,
	}
	if opts.Cursor {
		files[".cursorrules"] = agentDoc
	}
	if stackYAML != "" {
		files["stack.kd.yaml"] = stackYAML
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(opts.Dir, name), []byte(content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

func renderConfig(opts InitOptions) string {
	return fmt.Sprintf(
		"project: %s\nenvironment: %s\nprovider: %s\nregion: %s\nbackend: %s\n",
		opts.Project, opts.Environment, opts.Provider, opts.Region, opts.Backend,
	)
}

func renderGitignore() string {
	return "migrations/\n*.lock\n.DS_Store\n"
}

func renderTemplate(opts InitOptions) (string, error) {
	switch opts.Template {
	case "empty":
		return "", nil
	case "basic":
		return fmt.Sprintf(`kind: VPC
name: %s-vpc
spec:
  cidrBlock: 10.0.0.0/16
  enableDnsHostnames: true
  enableDnsSupport: true
---
kind: Subnet
name: %s-public-1
spec:
  vpcId: "${VPC.%s-vpc.id}"
  cidrBlock: 10.0.1.0/24
  availabilityZone: %sa
  mapPublicIpOnLaunch: true
`, opts.Project, opts.Project, opts.Project, opts.Region), nil
	default:
		return "", fmt.Errorf("unknown template %q (supported: basic, empty)", opts.Template)
	}
}

func printSummary(opts InitOptions) {
	fmt.Printf(
		"Initialized karnadhar project %q (provider=%s, region=%s, backend=%s)\n\n",
		opts.Project, opts.Provider, opts.Region, opts.Backend,
	)
	fmt.Println("Created:")
	fmt.Println("  - config.yaml")
	if opts.Template != "empty" {
		fmt.Printf("  - stack.kd.yaml (template: %s)\n", opts.Template)
	}
	fmt.Println("  - .gitignore")
	fmt.Println("  - AGENTS.md")
	if opts.Cursor {
		fmt.Println("  - .cursorrules")
	}
	fmt.Println("\nNext Steps:")
	if opts.Template != "empty" {
		fmt.Println("  1. Review stack.kd.yaml")
	} else {
		fmt.Println("  1. Add a *.kd.yaml resource manifest file")
	}
	fmt.Println("  2. Run `karnadhar plan` to preview changes")
	fmt.Println("  3. Run `karnadhar migrate` to apply your stack")
}
