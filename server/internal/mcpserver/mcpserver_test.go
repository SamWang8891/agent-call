package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SamWang8891/agent-call/server/internal/client"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

var _ Backend = (*client.Client)(nil)

type startArgs struct {
	req   model.CallRequest
	wait  bool
	waitS int
}

type turnArgs struct {
	id    string
	t     model.Turn
	async bool
	waitS int
}

type fakeBackend struct {
	starts  []startArgs
	turns   []turnArgs
	hangups []*model.Say
	start   func(model.CallRequest) (*model.CallOutcome, error)
}

func (f *fakeBackend) StartCall(_ context.Context, req model.CallRequest, wait bool, waitS int) (*model.CallOutcome, error) {
	f.starts = append(f.starts, startArgs{req, wait, waitS})
	if f.start != nil {
		return f.start(req)
	}
	return &model.CallOutcome{
		TurnOutcome: model.TurnOutcome{CallID: "c_1", Turn: 1, CallState: model.StatusEnded,
			Result: &model.TurnResult{Kind: model.KindSpeech, Text: model.Ptr("move it to ten")}},
		Status: model.StatusEnded, EndReason: model.Ptr(model.EndCompleted), Attempts: 1,
	}, nil
}

func (f *fakeBackend) Turn(_ context.Context, id string, t model.Turn, async bool, waitS int) (*model.TurnOutcome, error) {
	f.turns = append(f.turns, turnArgs{id, t, async, waitS})
	if id == "c_gone" {
		return nil, &client.APIError{Status: 409, Code: "call_ended", Message: "the call is over"}
	}
	return &model.TurnOutcome{CallID: id, Turn: 2, CallState: model.StatusWaitingCaller,
		Result: &model.TurnResult{Kind: model.KindDTMF, DTMF: model.Ptr("1")}}, nil
}

func (f *fakeBackend) Hangup(_ context.Context, id string, say *model.Say) (*model.CallOutcome, error) {
	f.hangups = append(f.hangups, say)
	return &model.CallOutcome{TurnOutcome: model.TurnOutcome{CallID: id, CallState: model.StatusEnded},
		Status: model.StatusEnded, EndReason: model.Ptr(model.EndHangupCaller), Attempts: 1}, nil
}

func (f *fakeBackend) GetCall(_ context.Context, id string) (*model.Call, error) {
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	return &model.Call{CallID: id, DeviceID: "d_1", DeviceName: "sam-iphone", Mode: "converse", Priority: "normal",
		Status: model.StatusEnded, EndReason: model.Ptr(model.EndCompleted), Attempts: 2, CreatedAt: at, AnsweredAt: &at, EndedAt: &at,
		Metadata: map[string]any{"source": "test"},
		Turns: []model.TurnRecord{{Turn: 1, Say: &model.Say{Text: "hi"},
			Listen: &model.Listen{Return: []string{"text"}, Reprompt: json.RawMessage(`{"text":"again?"}`)},
			Result: &model.TurnResult{Kind: model.KindSpeech, Text: model.Ptr("yes")}, StartedAt: at, EndedAt: &at}},
	}, nil
}

func connect(t *testing.T, b Backend) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := NewServer(b, "test").Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if out != nil && !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s structured content: %v", name, err)
		}
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestListTools(t *testing.T) {
	cs := connect(t, &fakeBackend{})
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		got[tl.Name] = tl
	}
	for _, name := range []string{"call_user", "call_turn", "call_hangup", "call_status"} {
		if got[name] == nil {
			t.Fatalf("tool %s missing", name)
		}
		if got[name].OutputSchema == nil {
			t.Errorf("tool %s has no output schema", name)
		}
	}
	d := got["call_user"].Description
	for _, rule := range []string{"spoken aloud", "No URLs, code, long digit strings or markdown", "call_turn or call_hangup", "caller_timeout_s (default 90 s)", "priority=urgent"} {
		if !strings.Contains(d, rule) {
			t.Errorf("call_user description lacks %q", rule)
		}
	}
}

func TestCallUserModes(t *testing.T) {
	tests := []struct {
		args       map[string]any
		mode       string
		ack        bool
		listenRet  string
		wantErrSub string
	}{
		{args: map[string]any{"message": "hi"}, mode: "text"},
		{args: map[string]any{"message": "hi", "expect": "none"}, mode: "announce"},
		{args: map[string]any{"message": "hi", "expect": "ack"}, mode: "announce", ack: true},
		{args: map[string]any{"message": "hi", "expect": "voice"}, mode: "voice", listenRet: "audio"},
		{args: map[string]any{"message": "hi", "keep_open": true}, mode: "converse"},
		{args: map[string]any{"message": "hi", "keep_open": true, "expect": "voice"}, mode: "converse", listenRet: "audio"},
		{args: map[string]any{"message": "hi", "keep_open": true, "expect": "ack"}, wantErrSub: "keep_open"},
		{args: map[string]any{"message": "hi", "expect": "shout"}, wantErrSub: "expect"},
		{args: map[string]any{"expect": "text"}, wantErrSub: "message"},
	}
	for _, tt := range tests {
		fb := &fakeBackend{}
		cs := connect(t, fb)
		res := call(t, cs, "call_user", tt.args, nil)
		if tt.wantErrSub != "" {
			if !res.IsError || !strings.Contains(text(res), tt.wantErrSub) || len(fb.starts) != 0 {
				t.Errorf("%v: want an error about %s, got %v %q", tt.args, tt.wantErrSub, res.IsError, text(res))
			}
			continue
		}
		if res.IsError || len(fb.starts) != 1 {
			t.Fatalf("%v: %q", tt.args, text(res))
		}
		s := fb.starts[0]
		ret := ""
		if s.req.Listen != nil {
			ret = strings.Join(s.req.Listen.Return, ",")
		}
		if s.req.Mode != tt.mode || s.req.Ack != tt.ack || ret != tt.listenRet || !s.wait || s.waitS != WaitS || s.req.Say.Text != "hi" {
			t.Errorf("%v: request %+v (listen %q) wait %v/%d", tt.args, s.req, ret, s.wait, s.waitS)
		}
	}
}

func TestCallUserOutput(t *testing.T) {
	fb := &fakeBackend{}
	cs := connect(t, fb)
	var out CallOutput
	res := call(t, cs, "call_user", map[string]any{"message": "Meeting at nine, move it?", "priority": "urgent", "device": "sam-iphone", "caller_name": "Hermes"}, &out)
	if res.IsError {
		t.Fatal(text(res))
	}
	r := fb.starts[0].req
	if r.Priority != "urgent" || r.Device != "sam-iphone" || r.CallerName != "Hermes" {
		t.Errorf("request = %+v", r)
	}
	if out.CallID != "c_1" || out.Status != "ended" || *out.EndReason != "completed" || out.Result == nil || *out.Result.Text != "move it to ten" {
		t.Errorf("output = %+v", out)
	}
	if s := text(res); !strings.Contains(s, `the user said "move it to ten"`) || !strings.Contains(s, "ended (completed)") {
		t.Errorf("summary = %q", s)
	}

	// Missed call and an open converse call.
	fb.start = func(model.CallRequest) (*model.CallOutcome, error) {
		return &model.CallOutcome{TurnOutcome: model.TurnOutcome{CallID: "c_2"}, Status: "ended", EndReason: model.Ptr("missed"), Attempts: 3}, nil
	}
	res = call(t, cs, "call_user", map[string]any{"message": "wake up"}, &out)
	if out.Result != nil || !strings.Contains(text(res), "nobody answered after 3 attempt(s)") {
		t.Errorf("missed: %+v %q", out, text(res))
	}
	fb.start = func(model.CallRequest) (*model.CallOutcome, error) {
		return &model.CallOutcome{TurnOutcome: model.TurnOutcome{CallID: "c_3", Turn: 1, CallState: "waiting_caller",
			Result: &model.TurnResult{Kind: "speech", Text: model.Ptr("sure")}}, Status: "active", Attempts: 1}, nil
	}
	res = call(t, cs, "call_user", map[string]any{"message": "got a minute?", "keep_open": true}, &out)
	if out.EndReason != nil || out.CallState != "waiting_caller" || !strings.Contains(text(res), "call_turn") {
		t.Errorf("converse: %+v %q", out, text(res))
	}

	fb.start = func(model.CallRequest) (*model.CallOutcome, error) {
		return nil, &client.APIError{Status: 409, Code: "device_busy", Message: "sam-iphone is in a call"}
	}
	res = call(t, cs, "call_user", map[string]any{"message": "hi"}, nil)
	if !res.IsError || !strings.Contains(text(res), "device_busy") {
		t.Errorf("busy: %v %q", res.IsError, text(res))
	}
}

func TestCallTurn(t *testing.T) {
	fb := &fakeBackend{}
	cs := connect(t, fb)
	var out TurnOutput
	res := call(t, cs, "call_turn", map[string]any{"call_id": "c_1", "message": "Press one to confirm."}, &out)
	if res.IsError {
		t.Fatal(text(res))
	}
	tr := fb.turns[0]
	if tr.id != "c_1" || tr.async || tr.waitS != WaitS || tr.t.Say.Text != "Press one to confirm." || tr.t.Listen.Return[0] != "text" {
		t.Errorf("turn args = %+v", tr)
	}
	if out.Turn != 2 || out.CallState != "waiting_caller" || *out.Result.DTMF != "1" {
		t.Errorf("output = %+v", out)
	}
	if s := text(res); !strings.Contains(s, `pressed "1"`) || !strings.Contains(s, "call_hangup") {
		t.Errorf("summary = %q", s)
	}

	call(t, cs, "call_turn", map[string]any{"call_id": "c_1", "message": "ok", "expect": "none"}, nil)
	if fb.turns[1].t.Listen != nil {
		t.Error("expect none still listens")
	}
	call(t, cs, "call_turn", map[string]any{"call_id": "c_1", "expect": "voice"}, nil)
	if tr := fb.turns[2].t; tr.Say != nil || tr.Listen.Return[0] != "audio" {
		t.Errorf("listen-only voice turn = %+v", tr)
	}
	if res := call(t, cs, "call_turn", map[string]any{"call_id": "c_1", "expect": "none"}, nil); !res.IsError {
		t.Error("empty turn accepted")
	}
	if res := call(t, cs, "call_turn", map[string]any{"call_id": "c_gone", "message": "hi"}, nil); !res.IsError || !strings.Contains(text(res), "call_ended") {
		t.Errorf("ended call: %q", text(res))
	}
	if res := call(t, cs, "call_turn", map[string]any{"message": "hi"}, nil); !res.IsError {
		t.Error("call_turn without call_id accepted")
	}
}

func TestHangupAndStatus(t *testing.T) {
	fb := &fakeBackend{}
	cs := connect(t, fb)
	var out CallOutput
	res := call(t, cs, "call_hangup", map[string]any{"call_id": "c_1", "message": "Talk later."}, &out)
	if res.IsError || fb.hangups[0] == nil || fb.hangups[0].Text != "Talk later." || *out.EndReason != "hangup_caller" {
		t.Fatalf("hangup: %+v %q", out, text(res))
	}
	call(t, cs, "call_hangup", map[string]any{"call_id": "c_1"}, nil)
	if fb.hangups[1] != nil {
		t.Error("hangup without message sent a say")
	}

	var st StatusOutput
	res = call(t, cs, "call_status", map[string]any{"call_id": "c_1"}, &st)
	if res.IsError {
		t.Fatal(text(res))
	}
	if st.CallID != "c_1" || st.Attempts != 2 || len(st.Turns) != 1 || st.Turns[0].Said != "hi" || *st.Turns[0].Result.Text != "yes" || st.Metadata["source"] != "test" {
		t.Errorf("status = %+v", st)
	}
	if s := text(res); !strings.Contains(s, "ended (completed)") || !strings.Contains(s, `the user said "yes"`) {
		t.Errorf("summary = %q", s)
	}
}

func TestDescribeResult(t *testing.T) {
	url := "https://x/v1/recordings/r_1.wav"
	tests := []struct {
		r    model.TurnResult
		want string
	}{
		{model.TurnResult{Kind: "speech", AudioURL: &url}, "recording: " + url},
		{model.TurnResult{Kind: "no_speech"}, "did not say anything"},
		{model.TurnResult{Kind: "hangup"}, "hung up"},
		{model.TurnResult{Kind: "none"}, "played"},
		{model.TurnResult{Kind: "speech", Text: model.Ptr("hi"), Error: "stt_failed: x"}, "error: stt_failed"},
	}
	for _, tt := range tests {
		if got := describeResult(&tt.r); !strings.Contains(got, tt.want) {
			t.Errorf("describeResult(%+v) = %q, want %q", tt.r, got, tt.want)
		}
	}
}
