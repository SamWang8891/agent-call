package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SamWang8891/agent-call/server/internal/mcpserver"
)

func init() {
	register("mcp", "Serve the agentcall tools to an agent over stdio (MCP)", runMCP)
}

func runMCP(args []string) int {
	return mcpMain(args, os.Stderr, &mcp.StdioTransport{})
}

func mcpMain(args []string, stderr io.Writer, t mcp.Transport) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	api := addAPIFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 64
	}
	cl, err := api.client()
	if err != nil {
		fmt.Fprintf(stderr, "agentcall mcp: %v\nPut AGENTCALL_URL and AGENTCALL_API_KEY in the env block of the MCP server config.\n", err)
		return 64
	}
	cl.UserAgent = "agentcall-mcp/" + version
	ctx, stop := signalContext()
	defer stop()
	err = mcpserver.NewServer(cl, version).Run(ctx, t)
	if err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(stderr, "agentcall mcp:", err)
		return 1
	}
	return 0
}
