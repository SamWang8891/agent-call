package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/model"
)

// callAPI is a fake agentcall server for agentcall call.
type callAPI struct {
	t      *testing.T
	events []string // SSE event lines (name, data JSON); nil = 404, "block" = never end
	block  bool
	call   model.Call

	mu     sync.Mutex
	posted *model.CallRequest
	hungUp bool
	gets   int
}

func ev(name, extra string) string {
	return fmt.Sprintf("event: %s\ndata: {\"event\":%q,\"call_id\":\"c_1\",\"ts\":\"2026-11-30T10:00:00Z\",\"attempt\":1%s}\n\n", name, name, extra)
}

func (a *callAPI) server() *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rk_t" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/calls":
			var req model.CallRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			a.mu.Lock()
			a.posted = &req
			a.mu.Unlock()
			if r.URL.RawQuery != "" {
				a.t.Errorf("agentcall call used query %q, want no wait", r.URL.RawQuery)
			}
			w.WriteHeader(202)
			_, _ = io.WriteString(w, `{"call_id":"c_1","turn":0,"result":null,"call_state":"pushing","status":"pushing","end_reason":null,"attempts":1}`)
		case r.Method == "GET" && r.URL.Path == "/v1/calls/c_1/events":
			if a.events == nil && !a.block {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"no events"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.Join(a.events, ""))
			w.(http.Flusher).Flush()
			if a.block {
				<-r.Context().Done()
			}
		case r.Method == "GET" && r.URL.Path == "/v1/calls/c_1":
			a.mu.Lock()
			a.gets++
			a.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(a.call)
		case r.Method == "POST" && r.URL.Path == "/v1/calls/c_1/hangup":
			a.mu.Lock()
			a.hungUp = true
			a.mu.Unlock()
			_, _ = io.WriteString(w, `{"call_id":"c_1","turn":0,"result":null,"call_state":"ended","status":"ended","end_reason":"hangup_caller","attempts":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	a.t.Cleanup(srv.Close)
	return srv
}

func runCallCmd(t *testing.T, srv *httptest.Server, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code := callMain(ctx, append([]string{"--server", srv.URL, "--api-key", "rk_t"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func endedCall(reason string, answered bool, result *model.TurnResult) model.Call {
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	c := model.Call{CallID: "c_1", DeviceID: "d_1", Mode: "text", Priority: "normal", Status: "ended",
		EndReason: model.Ptr(reason), Attempts: 1, CreatedAt: at, EndedAt: &at}
	if answered {
		c.AnsweredAt = &at
	}
	if result != nil {
		c.Turns = []model.TurnRecord{{Turn: 1, Say: &model.Say{Text: "x"}, Result: result, StartedAt: at, EndedAt: &at}}
	}
	return c
}

func TestCallAnswered(t *testing.T) {
	a := &callAPI{t: t,
		events: []string{
			": keepalive\n\n",
			ev("call.pushing", ""), ev("call.ringing", ""), ev("call.answered", ""),
			ev("turn.playing", `,"turn":1`), ev("turn.listening", `,"turn":1`), ev("turn.speech_started", `,"turn":1`),
			ev("turn.speech_ended", `,"turn":1`), ev("turn.processing", `,"turn":1`),
			ev("turn.result", `,"turn":1,"call_state":"ended","result":{"kind":"speech","text":"好，延到十點"}`),
			ev("call.ended", `,"end_reason":"completed"`),
		},
		call: endedCall("completed", true, &model.TurnResult{Kind: "speech", Text: model.Ptr("好，延到十點"), AudioURL: model.Ptr("https://x/v1/recordings/r_1.wav")}),
	}
	srv := a.server()
	code, out, errOut := runCallCmd(t, srv, "--say", "九點有會議，要延後嗎？", "--device", "sam-iphone", "--caller", "Hermes", "--urgent")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	for _, want := range []string{"call_id: c_1", "end_reason: completed", "result: speech", "text: 好，延到十點", "audio_url: https://x/v1/recordings/r_1.wav"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	for _, want := range []string{"pushing (attempt 1)", "ringing", "answered", "speaking", "listening", "transcribing", `result: speech "好，延到十點"`, "ended: completed"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	p := a.posted
	if p.Mode != "text" || p.Say.Text != "九點有會議，要延後嗎？" || p.Device != "sam-iphone" || p.CallerName != "Hermes" || p.Priority != "urgent" {
		t.Errorf("request = %+v", p)
	}
}

func TestCallExitCodes(t *testing.T) {
	tests := []struct {
		reason   string
		answered bool
		want     int
	}{
		{"missed", false, 2},
		{"push_failed", false, 2},
		{"declined", false, 3},
		{"error", false, 1},
		{"hangup_user", true, 0},
		{"error", true, 0},
	}
	for _, tt := range tests {
		a := &callAPI{t: t, events: []string{ev("call.ended", `,"end_reason":"`+tt.reason+`"`)}, call: endedCall(tt.reason, tt.answered, nil)}
		if code, _, errOut := runCallCmd(t, a.server(), "--say", "hi", "--expect", "none"); code != tt.want {
			t.Errorf("%s answered=%v: exit %d, want %d\n%s", tt.reason, tt.answered, code, tt.want, errOut)
		}
	}
}

func TestCallPollingFallback(t *testing.T) {
	a := &callAPI{t: t, call: endedCall("completed", true, &model.TurnResult{Kind: "dtmf", DTMF: model.Ptr("1")})}
	code, out, errOut := runCallCmd(t, a.server(), "--say", "hi", "--expect", "ack")
	if code != 0 || !strings.Contains(errOut, "polling") || !strings.Contains(out, "dtmf: 1") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	if !a.posted.Ack || a.posted.Mode != "announce" {
		t.Errorf("request = %+v", a.posted)
	}
}

func TestCallJSONAndVoice(t *testing.T) {
	a := &callAPI{t: t, events: []string{ev("call.ended", `,"end_reason":"completed"`)}, call: endedCall("completed", true, nil)}
	code, out, _ := runCallCmd(t, a.server(), "--say", "hi", "--expect", "voice", "--json")
	var c model.Call
	if code != 0 || json.Unmarshal([]byte(out), &c) != nil || c.CallID != "c_1" {
		t.Fatalf("exit %d, stdout %q", code, out)
	}
	if a.posted.Mode != "voice" || a.posted.Listen == nil || a.posted.Listen.Return[0] != "audio" {
		t.Errorf("request = %+v", a.posted)
	}
}

func TestCallConverseStopsAtWaitingCaller(t *testing.T) {
	c := endedCall("", true, &model.TurnResult{Kind: "speech", Text: model.Ptr("sure")})
	c.Status, c.EndReason, c.EndedAt = "waiting_caller", nil, nil
	a := &callAPI{t: t, block: true, events: []string{ev("call.answered", ""), ev("call.waiting_caller", "")}, call: c}
	code, out, errOut := runCallCmd(t, a.server(), "--say", "hi", "--mode", "converse")
	if code != 0 || !strings.Contains(out, "text: sure") || !strings.Contains(errOut, "/v1/calls/c_1/turn") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, out, errOut)
	}
	if a.posted.Mode != "converse" {
		t.Errorf("mode %q", a.posted.Mode)
	}
}

func TestCallGivesUp(t *testing.T) {
	c := endedCall("", false, nil)
	c.Status, c.EndReason = "ringing", nil
	a := &callAPI{t: t, block: true, events: []string{ev("call.ringing", "")}, call: c}
	start := time.Now()
	code, _, errOut := runCallCmd(t, a.server(), "--say", "hi", "--wait-s", "1")
	if code != 1 || !strings.Contains(errOut, "gave up after 1s") || time.Since(start) > 5*time.Second {
		t.Fatalf("exit %d after %v\n%s", code, time.Since(start), errOut)
	}
}

func TestCallInterruptHangsUp(t *testing.T) {
	c := endedCall("hangup_caller", false, nil)
	a := &callAPI{t: t, block: true, events: []string{ev("call.ringing", "")}, call: c}
	srv := a.server()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	var stdout, stderr bytes.Buffer
	code := callMain(ctx, []string{"--server", srv.URL, "--api-key", "rk_t", "--say", "hi"}, &stdout, &stderr)
	if code != 1 || !a.hungUp || !strings.Contains(stderr.String(), "hanging up") {
		t.Fatalf("exit %d hung up %v\n%s", code, a.hungUp, stderr.String())
	}
}

func TestCallUsage(t *testing.T) {
	t.Setenv("AGENTCALL_URL", "")
	t.Setenv("AGENTCALL_API_KEY", "")
	var o, e bytes.Buffer
	ctx := context.Background()
	for _, args := range [][]string{
		{},
		{"--say", "hi", "--expect", "maybe", "--server", "http://x", "--api-key", "k"},
		{"--say", "hi", "--mode", "yell", "--server", "http://x", "--api-key", "k"},
		{"--say", "hi"},
		{"--say", "hi", "--server", "http://x"},
		{"--say", "hi", "extra"},
	} {
		if code := callMain(ctx, args, &o, &e); code != 64 {
			t.Errorf("%v: exit %d, want 64", args, code)
		}
	}
	if !strings.Contains(e.String(), "AGENTCALL_API_KEY") {
		t.Errorf("stderr lacks the env hint:\n%s", e.String())
	}
}
