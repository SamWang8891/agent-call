package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg}})
}

func TestStartCall(t *testing.T) {
	var gotQuery, gotAuth, gotCT string
	var gotBody model.CallRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/calls" {
			http.NotFound(w, r)
			return
		}
		gotQuery, gotAuth, gotCT = r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		writeJSON(w, http.StatusOK, model.CallOutcome{
			TurnOutcome: model.TurnOutcome{CallID: "c_1", Turn: 1, CallState: "ended",
				Result: &model.TurnResult{Kind: model.KindSpeech, Text: model.Ptr("hi")}},
			Status: model.StatusEnded, EndReason: model.Ptr(model.EndCompleted), Attempts: 1,
		})
	}))
	defer srv.Close()

	c := New(srv.URL+"/", "rk_test")
	out, err := c.StartCall(ctxT(t), model.CallRequest{Say: &model.Say{Text: "hello"}, Mode: model.ModeText}, true, 300)
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "wait=true&wait_s=300" {
		t.Errorf("query = %q", gotQuery)
	}
	if gotAuth != "Bearer rk_test" || gotCT != "application/json" {
		t.Errorf("auth %q ct %q", gotAuth, gotCT)
	}
	if gotBody.Say == nil || gotBody.Say.Text != "hello" || gotBody.Mode != "text" {
		t.Errorf("body = %+v", gotBody)
	}
	if out.CallID != "c_1" || out.Result == nil || *out.Result.Text != "hi" || *out.EndReason != "completed" || out.Attempts != 1 {
		t.Errorf("outcome = %+v", out)
	}

	// No wait: no query at all.
	if _, err := c.StartCall(ctxT(t), model.CallRequest{Say: &model.Say{Text: "x"}}, false, 300); err != nil {
		t.Fatal(err)
	}
	if gotQuery != "" {
		t.Errorf("no-wait query = %q", gotQuery)
	}
}

func TestAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/calls":
			writeErr(w, http.StatusConflict, "device_busy", "sam-iphone is in a call")
		default:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "upstream down\n")
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "k")

	_, err := c.StartCall(ctxT(t), model.CallRequest{Say: &model.Say{Text: "x"}}, false, 0)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 409 || ae.Code != "device_busy" || ae.Message != "sam-iphone is in a call" {
		t.Fatalf("err = %#v", err)
	}
	if ErrorCode(err) != "device_busy" || !strings.Contains(err.Error(), "device_busy") {
		t.Errorf("ErrorCode/Error: %q", err)
	}

	_, err = c.GetCall(ctxT(t), "c_x")
	if !errors.As(err, &ae) || ae.Status != 502 || ae.Code != "" || ae.Message != "upstream down" {
		t.Fatalf("plain error = %#v", err)
	}
}

func TestCallEndpoints(t *testing.T) {
	type seen struct{ method, path, query, auth, body string }
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, seen{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), strings.TrimSpace(string(b))})
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/calls/c_1":
			writeJSON(w, 200, model.Call{CallID: "c_1", Status: "ended", Turns: []model.TurnRecord{{Turn: 1}}})
		case r.Method == "POST" && r.URL.Path == "/v1/calls/c_1/turn":
			writeJSON(w, 202, model.TurnOutcome{CallID: "c_1", Turn: 2, CallState: "listening"})
		case r.Method == "POST" && r.URL.Path == "/v1/calls/c_1/hangup":
			writeJSON(w, 200, model.CallOutcome{TurnOutcome: model.TurnOutcome{CallID: "c_1"}, Status: "ended", EndReason: model.Ptr("hangup_caller")})
		case r.Method == "GET" && r.URL.Path == "/v1/recordings/r_ABC.wav":
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = io.WriteString(w, "RIFFdata")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "k")
	ctx := ctxT(t)

	call, err := c.GetCall(ctx, "c_1")
	if err != nil || call.CallID != "c_1" || len(call.Turns) != 1 {
		t.Fatalf("GetCall = %+v, %v", call, err)
	}
	to, err := c.Turn(ctx, "c_1", model.Turn{Say: &model.Say{Text: "next"}}, true, 0)
	if err != nil || to.Turn != 2 || to.CallState != "listening" {
		t.Fatalf("Turn = %+v, %v", to, err)
	}
	if _, err := c.Turn(ctx, "c_1", model.Turn{Listen: &model.Listen{Return: []string{"text"}}}, false, 120); err != nil {
		t.Fatal(err)
	}
	co, err := c.Hangup(ctx, "c_1", &model.Say{Text: "bye"})
	if err != nil || *co.EndReason != "hangup_caller" {
		t.Fatalf("Hangup = %+v, %v", co, err)
	}
	if _, err := c.Hangup(ctx, "c_1", nil); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"r_ABC", "r_ABC.wav", "https://elsewhere.example/v1/recordings/r_ABC.wav"} {
		b, err := c.DownloadRecording(ctx, ref)
		if err != nil || string(b) != "RIFFdata" {
			t.Fatalf("DownloadRecording(%q) = %q, %v", ref, b, err)
		}
	}

	want := []seen{
		{"GET", "/v1/calls/c_1", "", "Bearer k", ""},
		{"POST", "/v1/calls/c_1/turn", "async=true", "Bearer k", `{"say":{"text":"next"}}`},
		{"POST", "/v1/calls/c_1/turn", "wait_s=120", "Bearer k", `{"listen":{"return":["text"]}}`},
		{"POST", "/v1/calls/c_1/hangup", "", "Bearer k", `{"say":{"text":"bye"}}`},
		{"POST", "/v1/calls/c_1/hangup", "", "Bearer k", `{}`},
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("request %d = %+v, want %+v", i, got[i], w)
		}
	}
}

func TestDeviceEndpoints(t *testing.T) {
	type seen struct{ method, path, auth, body string }
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, seen{r.Method, r.URL.Path, r.Header.Get("Authorization"), strings.TrimSpace(string(b))})
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/devices":
			writeJSON(w, 200, model.DeviceList{Devices: []model.Device{{ID: "d_1", Name: "sam-iphone", Platform: "ios"}}})
		case r.Method == "GET" && r.URL.Path == "/v1/devices/d_1":
			writeJSON(w, 200, model.Device{ID: "d_1", Name: "sam-iphone"})
		case r.Method == "DELETE" && r.URL.Path == "/v1/devices/d_1":
			w.WriteHeader(204)
		case r.Method == "POST" && r.URL.Path == "/v1/devices/pair-codes":
			writeJSON(w, 201, model.PairCodeResponse{Code: "K7QF-3MZD", Name: "sam-iphone", PairURL: "agentcall://pair?code=K7QF-3MZD"})
		case r.Method == "POST" && r.URL.Path == "/v1/devices/pair":
			writeJSON(w, 201, model.PairResponse{DeviceID: "d_2", DeviceSecret: "ds_x", Name: "fake"})
		case r.Method == "PUT" && r.URL.Path == "/v1/devices/d_2/token":
			w.WriteHeader(204)
		case r.Method == "POST" && r.URL.Path == "/v1/devices/d_2/test-call":
			writeJSON(w, 202, model.TestCallResponse{CallID: "c_9"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := ctxT(t)
	c := New(srv.URL, "rk")

	devs, err := c.ListDevices(ctx)
	if err != nil || len(devs) != 1 || devs[0].Name != "sam-iphone" {
		t.Fatalf("ListDevices = %+v, %v", devs, err)
	}
	if d, err := c.GetDevice(ctx, "d_1"); err != nil || d.ID != "d_1" {
		t.Fatalf("GetDevice = %+v, %v", d, err)
	}
	if err := c.DeleteDevice(ctx, "d_1"); err != nil {
		t.Fatal(err)
	}
	pc, err := c.CreatePairCode(ctx, "sam-iphone")
	if err != nil || pc.Code != "K7QF-3MZD" {
		t.Fatalf("CreatePairCode = %+v, %v", pc, err)
	}
	pr, err := c.Pair(ctx, model.PairRequest{Code: "K7QF-3MZD", Name: "fake", VoIPToken: "fake", APNsEnv: "sandbox", Platform: "ios"})
	if err != nil || pr.DeviceID != "d_2" {
		t.Fatalf("Pair = %+v, %v", pr, err)
	}
	dc := NewDevice(srv.URL, "d_2", "ds_x")
	if err := dc.UpdateToken(ctx, "", model.TokenUpdate{VoIPToken: "ab12"}); err != nil {
		t.Fatal(err)
	}
	if tc, err := dc.TestCall(ctx, "", model.TestCallRequest{DelayS: model.Ptr(0)}); err != nil || tc.CallID != "c_9" {
		t.Fatalf("TestCall = %+v, %v", tc, err)
	}

	want := []seen{
		{"GET", "/v1/devices", "Bearer rk", ""},
		{"GET", "/v1/devices/d_1", "Bearer rk", ""},
		{"DELETE", "/v1/devices/d_1", "Bearer rk", ""},
		{"POST", "/v1/devices/pair-codes", "Bearer rk", `{"name":"sam-iphone"}`},
		{"POST", "/v1/devices/pair", "", `{"code":"K7QF-3MZD","name":"fake","platform":"ios","voip_token":"fake","apns_env":"sandbox"}`},
		{"PUT", "/v1/devices/d_2/token", "Bearer ds_x", `{"voip_token":"ab12"}`},
		{"POST", "/v1/devices/d_2/test-call", "Bearer ds_x", `{"delay_s":0}`},
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("request %d = %+v, want %+v", i, got[i], w)
		}
	}
}

func sseServer(t *testing.T, path, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			writeErr(w, 404, "not_found", "no such stream")
			return
		}
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEvents(t *testing.T) {
	body := ": keepalive\n\n" +
		"event: call.pushing\ndata: {\"event\":\"call.pushing\",\"call_id\":\"c_1\",\"ts\":\"2026-11-30T10:00:00Z\",\"attempt\":1}\n\n" +
		"retry: 1000\nid: 7\n" +
		"event: turn.result\r\ndata: {\"event\":\"turn.result\",\"call_id\":\"c_1\",\"ts\":\"2026-11-30T10:00:01Z\",\"attempt\":1,\r\n" +
		"data: \"turn\":1,\"call_state\":\"ended\",\"result\":{\"kind\":\"speech\",\"text\":\"ok\"}}\r\n\r\n" +
		"event: call.ended\ndata: {\"call_id\":\"c_1\",\"ts\":\"2026-11-30T10:00:02Z\",\"attempt\":1,\"end_reason\":\"completed\"}\n\n" +
		"event: call.pushing\ndata: {\"event\":\"call.pushing\",\"call_id\":\"c_1\",\"ts\":\"2026-11-30T10:00:03Z\",\"attempt\":2}\n\n"
	srv := sseServer(t, "/v1/calls/c_1/events", body)
	evs, errc := New(srv.URL, "k").Events(ctxT(t), "c_1")
	var got []model.Event
	for ev := range evs {
		got = append(got, ev)
	}
	if err := <-errc; err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d events: %+v", len(got), got)
	}
	if got[0].Event != model.EvPushing || got[0].Attempt != 1 || got[0].TS.IsZero() {
		t.Errorf("event 0 = %+v", got[0])
	}
	res, _ := got[1].Fields["result"].(map[string]any)
	if got[1].Event != model.EvResult || got[1].Fields["call_state"] != "ended" || res["text"] != "ok" {
		t.Errorf("event 1 = %+v", got[1])
	}
	// The name falls back to the SSE event line.
	if got[2].Event != model.EvEnded || got[2].Fields["end_reason"] != "completed" {
		t.Errorf("event 2 = %+v", got[2])
	}
}

func TestEventsErrors(t *testing.T) {
	srv := sseServer(t, "/v1/calls/c_1/events",
		"event: call.ringing\ndata: {\"event\":\"call.ringing\",\"call_id\":\"c_1\",\"ts\":\"2026-11-30T10:00:00Z\",\"attempt\":1}\n\n"+
			"event: call.answered\ndata: {\"event\":\"call.ans") // cut mid-event
	c := New(srv.URL, "k")

	evs, errc := c.Events(ctxT(t), "c_1")
	n := 0
	for range evs {
		n++
	}
	if err := <-errc; !errors.Is(err, ErrStreamClosed) || n != 1 {
		t.Fatalf("EOF before call.ended: n=%d err=%v", n, err)
	}

	evs, errc = c.Events(ctxT(t), "c_unknown")
	for range evs {
		t.Fatal("event from a failed stream")
	}
	if err := <-errc; ErrorCode(err) != "not_found" {
		t.Fatalf("404 err = %v", err)
	}
}

func TestEventsCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	evs, errc := New(srv.URL, "k").Events(ctx, "c_1")
	time.AfterFunc(50*time.Millisecond, cancel)
	for range evs {
	}
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestFakePush(t *testing.T) {
	p := push.Payload{V: 1, Type: "call", CallID: "c_1", Attempt: 2, Mode: "text", RingTimeoutS: 45, WSURL: "ws://x/v1/media/c_1", CallToken: "tok"}
	b, err := p.Body()
	if err != nil {
		t.Fatal(err)
	}
	cancelBody, _ := push.Payload{V: 1, Type: "cancel", CallID: "c_1"}.Body()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/devices/d_1/fake-push" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, ": hi\n\nevent: other\ndata: {}\n\nevent: push\ndata: %s\n\nevent: push\ndata: %s\n\n", b, cancelBody)
	}))
	defer srv.Close()

	pc, errc := NewDevice(srv.URL, "d_1", "ds_s").FakePush(ctxT(t), "")
	var got []push.Payload
	for p := range pc {
		got = append(got, p)
	}
	if err := <-errc; !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("err = %v", err)
	}
	if auth != "Bearer ds_s" {
		t.Errorf("auth = %q", auth)
	}
	if len(got) != 2 || got[0] != p || got[1].Type != "cancel" || got[1].CallID != "c_1" {
		t.Fatalf("payloads = %+v", got)
	}
}

func TestApplyExpect(t *testing.T) {
	tests := []struct {
		expect, mode string
		wantMode     string
		wantAck      bool
		wantReturn   []string
		wantErr      bool
	}{
		{"", "", "text", false, nil, false},
		{"none", "", "announce", false, nil, false},
		{"ack", "", "announce", true, nil, false},
		{"text", "", "text", false, nil, false},
		{"voice", "", "voice", false, []string{"audio"}, false},
		{"voice", "converse", "converse", false, []string{"audio"}, false},
		{"ack", "text", "text", false, nil, false},
		{"voice", "announce", "announce", false, nil, false},
		{"ack", "announce", "announce", true, nil, false},
		{"maybe", "", "", false, nil, true},
		{"text", "shout", "", false, nil, true},
	}
	for _, tt := range tests {
		var req model.CallRequest
		err := ApplyExpect(&req, tt.expect, tt.mode)
		if (err != nil) != tt.wantErr {
			t.Errorf("%q/%q: err = %v", tt.expect, tt.mode, err)
			continue
		}
		if tt.wantErr {
			continue
		}
		var ret []string
		if req.Listen != nil {
			ret = req.Listen.Return
		}
		if req.Mode != tt.wantMode || req.Ack != tt.wantAck || fmt.Sprint(ret) != fmt.Sprint(tt.wantReturn) {
			t.Errorf("%q/%q: mode %q ack %v return %v", tt.expect, tt.mode, req.Mode, req.Ack, ret)
		}
	}
}
