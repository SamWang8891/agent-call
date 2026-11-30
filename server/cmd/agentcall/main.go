// Command agentcall is the server, the CLI, the MCP server and the test tools in
// one binary. Each subcommand lives in its own file and registers itself.
package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// version is set with -ldflags "-X main.version=…".
var version = "dev"

type command struct {
	name    string
	summary string
	run     func(args []string) int // exit code
}

var commands = map[string]command{}

func register(name, summary string, run func(args []string) int) {
	commands[name] = command{name: name, summary: summary, run: run}
}

func usage() {
	fmt.Fprintf(os.Stderr, "agentcall %s — native iPhone calls for agents\n\nUsage: agentcall <command> [flags]\n\nCommands:\n", version)
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(os.Stderr, "  %-12s %s\n", n, commands[n].summary)
	}
	fmt.Fprintln(os.Stderr, "\nRun 'agentcall <command> -h' for the flags of one command.")
}

func main() {
	if len(os.Args) < 2 || strings.HasPrefix(os.Args[1], "-") && os.Args[1] != "--version" {
		usage()
		os.Exit(64)
	}
	if os.Args[1] == "--version" || os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(64)
	}
	os.Exit(cmd.run(os.Args[2:]))
}

// envOr returns the environment variable or def.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
