package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/SamWang8891/agent-call/server/internal/auth"
)

func init() {
	register("apikey", "Create an API key: agentcall apikey new --name hermes", runAPIKey)
}

func runAPIKey(args []string) int {
	if len(args) == 0 || args[0] != "new" {
		fmt.Fprintln(os.Stderr, "usage: agentcall apikey new --name <name>")
		return 64
	}
	fs := flag.NewFlagSet("apikey new", flag.ContinueOnError)
	name := fs.String("name", "", "key name recorded on every call (e.g. hermes, cli)")
	if err := fs.Parse(args[1:]); err != nil {
		return 64
	}
	if *name == "" {
		fmt.Fprintln(os.Stderr, "--name is required")
		return 64
	}
	key := auth.NewSecret("rk_")
	fmt.Printf("API key (shown once, give it to the caller):\n  %s\n\nAdd this line under api_keys: in config.yaml:\n%s\n", key, auth.FormatAPIKeyLine(*name, key))
	return 0
}
