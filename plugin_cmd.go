package main

import (
	"fmt"
	"os"

	"github.com/adu013/karnadhar/internal/plugin"
)

func runPlugin() {
	if len(os.Args) < 3 {
		fatal("usage: karnadhar plugin <install|list> [provider]")
	}
	switch os.Args[2] {
	case "install":
		if len(os.Args) < 4 {
			fatal("usage: karnadhar plugin install <provider> (e.g., aws, gcp, digitalocean)")
		}
		providerName := os.Args[3]
		ver := "latest"
		if len(os.Args) >= 5 {
			ver = os.Args[4]
		}
		fmt.Printf("Installing provider plugin %q...\n", providerName)
		dest, err := plugin.Install(providerName, ver)
		if err != nil {
			fatal("plugin install failed: %v", err)
		}
		fmt.Printf("Installed %s\n", dest)
	case "list":
		items, err := plugin.ListInstalled()
		if err != nil {
			fatal("plugin list failed: %v", err)
		}
		if len(items) == 0 {
			fmt.Println("No provider plugins installed in ~/.karnadhar/plugins/")
			return
		}
		for _, item := range items {
			fmt.Printf("  - %s\n", item)
		}
	default:
		fatal("unknown plugin subcommand %q (supported: install, list )", os.Args[2])
	}
}
