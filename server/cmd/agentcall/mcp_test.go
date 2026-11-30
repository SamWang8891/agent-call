package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPNeedsCredentials(t *testing.T) {
	t.Setenv("AGENTCALL_URL", "")
	t.Setenv("AGENTCALL_API_KEY", "")
	var stderr bytes.Buffer
	if code := mcpMain(nil, &stderr, nil); code != 64 || !strings.Contains(stderr.String(), "AGENTCALL_URL") {
		t.Fatalf("code %d, stderr %q", code, stderr.String())
	}
}

func TestMCPServesTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rk_x" || r.URL.Path != "/v1/calls/c_1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"call_id":"c_1","device_id":"d_1","mode":"text","priority":"normal","status":"ended","end_reason":"completed","attempts":1,"created_at":"2026-11-30T10:00:00Z","turns":[]}`))
	}))
	defer srv.Close()
	t.Setenv("AGENTCALL_URL", srv.URL)
	t.Setenv("AGENTCALL_API_KEY", "rk_x")

	st, ct := mcp.NewInMemoryTransports()
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- mcpMain(nil, &stderr, st) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "call_status", Arguments: map[string]any{"call_id": "c_1"}})
	if err != nil || res.IsError {
		t.Fatalf("call_status: %v %+v", err, res)
	}
	if txt := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(txt, "ended (completed)") {
		t.Errorf("summary %q", txt)
	}
	_ = cs.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mcpMain did not return after the client left")
	}
}
