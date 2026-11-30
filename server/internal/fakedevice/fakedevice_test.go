package fakedevice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

const (
	testDevice = "d_TEST"
	testSecret = "ds_test"
	testToken  = "tok"
)

// fakeServer speaks the server side: the fake push SSE stream and the media
// WebSocket, whose behavior each test scripts.
type fakeServer struct {
	t      *testing.T
	srv    *httptest.Server
	pushes chan []byte
	// media runs one accepted media socket; n counts sockets from 1.
	media  func(p *peer, n int)
	conns  atomic.Int32
	reject atomic.Int32 // non-zero: refuse media upgrades with this status
}

func newFakeServer(t *testing.T, media func(p *peer, n int)) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t, pushes: make(chan []byte, 8), media: media}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/devices/{id}/fake-push", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != testDevice || r.Header.Get("Authorization") != "Bearer "+testSecret {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":"unauthorized","message":"bad device secret"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fmt.Fprint(w, ": subscribed\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case b := <-f.pushes:
				fmt.Fprintf(w, "event: push\ndata: %s\n\n", b)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("GET /v1/media/{call_id}", func(w http.ResponseWriter, r *http.Request) {
		n := int(f.conns.Add(1))
		if st := int(f.reject.Load()); st != 0 {
			w.WriteHeader(st)
			fmt.Fprint(w, `{"error":{"code":"call_ended","message":"over"}}`)
			return
		}
		if r.URL.Query().Get("token") != testToken {
			t.Errorf("media token = %q", r.URL.Query().Get("token"))
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		f.media(&peer{t: t, ctx: ctx, c: c}, n)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) call(callID string, attempt, ringS int) push.Payload {
	return push.Payload{V: 1, Type: "call", CallID: callID, Attempt: attempt, CallerName: "test", Handle: "agentcall",
		HandleType: "generic", Mode: "text", Priority: "normal", RingTimeoutS: ringS,
		WSURL: "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/v1/media/" + callID, CallToken: testToken}
}

func (f *fakeServer) push(p push.Payload) {
	b, err := p.Body()
	if err != nil {
		f.t.Fatal(err)
	}
	f.pushes <- b
}

func startDevice(t *testing.T, f *fakeServer, opts Options) *Device {
	t.Helper()
	opts.Server, opts.DeviceID, opts.DeviceSecret = f.srv.URL, testDevice, testSecret
	d := New(opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	select {
	case <-d.Ready():
	case err := <-done:
		t.Fatalf("Run ended early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("device never subscribed")
	}
	return d
}

func wait(t *testing.T, d *Device, callID string) CallLog {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l, err := d.WaitCall(ctx, callID, true)
	if err != nil {
		t.Fatalf("WaitCall(%s): %v (logs %+v)", callID, err, d.Calls())
	}
	return l
}

// peer is the server end of one media socket.
type peer struct {
	t   *testing.T
	ctx context.Context
	c   *websocket.Conn
}

func (p *peer) send(m Msg) {
	b, _ := json.Marshal(m)
	if err := p.c.Write(p.ctx, websocket.MessageText, b); err != nil {
		p.t.Errorf("server send %s: %v", m.Type, err)
	}
}

func (p *peer) sendAudio(b []byte) {
	if err := p.c.Write(p.ctx, websocket.MessageBinary, b); err != nil {
		p.t.Errorf("server send audio: %v", err)
	}
}

// read returns the next frame: a control message or audio.
func (p *peer) read() (Msg, []byte, error) {
	typ, b, err := p.c.Read(p.ctx)
	if err != nil {
		return Msg{}, nil, err
	}
	if typ == websocket.MessageBinary {
		return Msg{}, b, nil
	}
	var m Msg
	if err := json.Unmarshal(b, &m); err != nil {
		return Msg{}, nil, err
	}
	return m, nil, nil
}

// expect reads control messages, skipping audio and pings, until one arrives;
// it must be of type typ.
func (p *peer) expect(typ string) Msg {
	p.t.Helper()
	for {
		m, b, err := p.read()
		if err != nil {
			p.t.Errorf("waiting for %s: %v", typ, err)
			return Msg{}
		}
		if b != nil || m.Type == "ping" {
			continue
		}
		if m.Type != typ {
			p.t.Errorf("got %s %+v, want %s", m.Type, m, typ)
		}
		return m
	}
}

// audioFrames reads n uplink audio frames, failing on control messages.
func (p *peer) audioFrames(n int) [][]byte {
	p.t.Helper()
	var out [][]byte
	for len(out) < n {
		m, b, err := p.read()
		if err != nil {
			p.t.Errorf("reading audio: %v", err)
			return out
		}
		if b == nil {
			if m.Type != "ping" {
				p.t.Errorf("got %s while waiting for audio", m.Type)
			}
			continue
		}
		out = append(out, b)
	}
	return out
}

// expectClose reads until the device closes the socket; only audio and pings
// may arrive before.
func (p *peer) expectClose() {
	p.t.Helper()
	for {
		m, b, err := p.read()
		if err != nil {
			return
		}
		if b == nil && m.Type != "ping" {
			p.t.Errorf("got %s %+v, want the socket to close", m.Type, m)
		}
	}
}

func chunks(b []byte, n int) [][]byte {
	var out [][]byte
	for len(b) > 0 {
		k := min(n, len(b))
		out = append(out, b[:k])
		b = b[k:]
	}
	return out
}

func TestAnswerTextFlow(t *testing.T) {
	clip := audio.Tone(440, 70, audio.MicRate, 0.5) // 3.5 frames
	play := audio.Tone(300, 300, audio.PlayRate, 0.5)
	f := newFakeServer(t, func(p *peer, n int) {
		h := p.expect("hello")
		if h.CallID != "c_1" || h.Attempt != 1 || h.AppVersion != "test-1" || h.State != "ringing" {
			t.Errorf("hello = %+v", h)
		}
		p.expect("answered")
		p.send(Msg{Type: "ping"})
		p.expect("pong")

		p.send(Msg{Type: "play_start", Seq: 1, SampleRate: audio.PlayRate})
		start := time.Now()
		for _, c := range chunks(play, maxPlayFrameBytes) {
			p.sendAudio(c)
		}
		p.send(Msg{Type: "play_end", Seq: 1})
		if m := p.expect("playback_done"); m.Seq != 1 {
			t.Errorf("playback_done seq %d", m.Seq)
		}
		if el := time.Since(start); el < 290*time.Millisecond || el > 700*time.Millisecond {
			t.Errorf("playback_done after %v, want about 300ms", el)
		}

		p.send(Msg{Type: "listen", Seq: 2, Cue: "beep", MaxSeconds: 1})
		listenAt := time.Now()
		frames := p.audioFrames(10)
		if el := time.Since(listenAt); el < beepDelay-10*time.Millisecond {
			t.Errorf("mic audio after %v, want the %v beep first", el, beepDelay)
		}
		want := make([]byte, 4*micFrameBytes)
		copy(want, clip)
		for i, fr := range frames {
			if len(fr) != micFrameBytes {
				t.Errorf("frame %d is %d bytes", i, len(fr))
			}
		}
		if got := bytes.Join(frames[:4], nil); !bytes.Equal(got, want) {
			t.Error("first 4 frames are not the padded mic clip")
		}
		if got := bytes.Join(frames[4:], nil); !bytes.Equal(got, make([]byte, len(got))) {
			t.Error("frames after the clip are not silence")
		}
		p.send(Msg{Type: "stop_listening", Seq: 2})
		p.send(Msg{Type: "earcon", Name: "processing_loop", Loop: true})
		p.send(Msg{Type: "earcon_stop"})
		p.send(Msg{Type: "from_the_future", Detail: "ignored"})
		p.send(Msg{Type: "hangup", Reason: "completed"})
		p.expectClose()
	})
	d := startDevice(t, f, Options{AppVersion: "test-1", Script: Always(Attempt{Mic: [][]byte{clip}})})
	f.push(f.call("c_1", 1, 45))
	l := wait(t, d, "c_1")

	if l.EndedBy != EndRemote || l.EndReason != "completed" || l.AnsweredAt.IsZero() || l.Connects != 1 {
		t.Errorf("log = ended_by %s reason %s answered %v connects %d", l.EndedBy, l.EndReason, l.AnsweredAt, l.Connects)
	}
	if !bytes.Equal(l.AudioBySeq[1], play) || !slices.Equal(l.PlaySeqs, []int{1}) || !bytes.Equal(l.Audio(), play) {
		t.Errorf("audio: %d bytes, seqs %v", len(l.AudioBySeq[1]), l.PlaySeqs)
	}
	wantAll := []string{"hello", "answered", "play_start", "play_end", "playback_done", "listen", "stop_listening", "earcon", "earcon_stop", "from_the_future", "hangup"}
	if !slices.Equal(l.Types(), wantAll) {
		t.Errorf("types %v, want %v", l.Types(), wantAll)
	}
	if l.Count("play_start") != 1 || l.Count("playback_done") != 1 || l.Count("dtmf") != 0 {
		t.Errorf("counts: play_start %d playback_done %d", l.Count("play_start"), l.Count("playback_done"))
	}
	if !l.Saw("earcon", "processing_loop") || l.Saw("earcon", "done") || !l.Saw("hangup", "completed") || !l.Saw("listen", "") {
		t.Error("Saw gives wrong answers")
	}
	wantRecv := []string{"play_start", "play_end", "listen", "stop_listening", "earcon", "earcon_stop", "from_the_future", "hangup"}
	if !slices.Equal(l.ReceivedTypes(), wantRecv) {
		t.Errorf("received %v, want %v", l.ReceivedTypes(), wantRecv)
	}
	if want := []string{"hello", "answered", "playback_done"}; !slices.Equal(l.SentTypes(), want) {
		t.Errorf("sent %v, want %v", l.SentTypes(), want)
	}
	if l.MicFrames < 10 || len(l.Errors) != 0 {
		t.Errorf("mic frames %d, errors %v", l.MicFrames, l.Errors)
	}
	if e := l.ReceivedOf("earcon"); len(e) != 1 || e[0].Name != "processing_loop" || !e[0].Loop {
		t.Errorf("earcon = %+v", e)
	}
}

func TestDecline(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		at := time.Now()
		p.expect("declined")
		if el := time.Since(at); el < 40*time.Millisecond {
			t.Errorf("declined after %v, want AnswerAfter 50ms", el)
		}
		p.expectClose()
	})
	d := startDevice(t, f, Options{Script: Always(Attempt{Action: Decline, AnswerAfter: 50 * time.Millisecond})})
	f.push(f.call("c_2", 1, 45))
	l := wait(t, d, "c_2")
	if l.EndedBy != EndDeclined || !slices.Equal(l.SentTypes(), []string{"hello", "declined"}) || !l.AnsweredAt.IsZero() {
		t.Errorf("log = %+v", l)
	}
}

func TestIgnoreRingTimeout(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		if m := p.expect("ended"); m.Reason != "ring_timeout" {
			t.Errorf("ended reason %q", m.Reason)
		}
		p.expectClose()
	})
	d := startDevice(t, f, Options{Script: Always(Attempt{Action: Ignore})})
	start := time.Now()
	f.push(f.call("c_3", 1, 1))
	l := wait(t, d, "c_3")
	if el := time.Since(start); el < 950*time.Millisecond || el > 3*time.Second {
		t.Errorf("ring timeout after %v, want about 1s", el)
	}
	if l.EndedBy != EndRingTimeout {
		t.Errorf("ended by %s", l.EndedBy)
	}
}

func TestOffline(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) { t.Error("an offline device connected") })
	var ended atomic.Int32
	d := startDevice(t, f, Options{Script: Always(Attempt{Action: Offline}), OnCallEnd: func(CallLog) { ended.Add(1) }})
	f.push(f.call("c_4", 1, 45))
	l := wait(t, d, "c_4")
	if l.EndedBy != EndOffline || l.Connects != 0 || f.conns.Load() != 0 || ended.Load() != 1 {
		t.Errorf("log = %+v, conns %d, OnCallEnd %d", l, f.conns.Load(), ended.Load())
	}
}

func TestDTMF(t *testing.T) {
	play := audio.Tone(300, 1000, audio.PlayRate, 0.5)
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		p.expect("answered")
		p.send(Msg{Type: "play_start", Seq: 1, SampleRate: audio.PlayRate})
		start := time.Now()
		for _, c := range chunks(play, maxPlayFrameBytes) {
			p.sendAudio(c)
		}
		p.send(Msg{Type: "play_end", Seq: 1})
		if m := p.expect("dtmf"); m.Digits != "#" {
			t.Errorf("dtmf during play = %q", m.Digits)
		}
		// Cut the clip short: listen flushes it, so no playback_done.
		p.send(Msg{Type: "listen", Seq: 2, Cue: "none", MaxSeconds: 1})
		if m := p.expect("dtmf"); m.Digits != "5" {
			t.Errorf("dtmf on listen = %q", m.Digits)
		}
		for _, fr := range p.audioFrames(3) {
			if !bytes.Equal(fr, make([]byte, micFrameBytes)) {
				t.Error("audio after DTMF is not silence")
			}
		}
		// Read on past the time the clip would have ended.
		for time.Since(start) < 1300*time.Millisecond {
			p.audioFrames(1)
		}
		p.send(Msg{Type: "stop_listening", Seq: 2})
		p.send(Msg{Type: "hangup", Reason: "completed"})
		p.expectClose()
	})
	d := startDevice(t, f, Options{Realtime: true, Script: Always(Attempt{DTMFDuringPlay: "#", DTMFOnListen: []string{"5"}})})
	f.push(f.call("c_5", 1, 45))
	l := wait(t, d, "c_5")
	if want := []string{"hello", "answered", "dtmf", "dtmf"}; !slices.Equal(l.SentTypes(), want) {
		t.Errorf("sent %v, want %v (no playback_done)", l.SentTypes(), want)
	}
	if len(l.Errors) != 0 {
		t.Errorf("errors %v", l.Errors)
	}
}

func TestHangupAfter(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		p.expect("answered")
		at := time.Now()
		if m := p.expect("ended"); m.Reason != "user_hangup" {
			t.Errorf("ended reason %q", m.Reason)
		}
		if el := time.Since(at); el < 90*time.Millisecond {
			t.Errorf("hung up after %v, want 100ms", el)
		}
		p.expectClose()
	})
	d := startDevice(t, f, Options{Script: Always(Attempt{HangupAfter: 100 * time.Millisecond})})
	f.push(f.call("c_6", 1, 45))
	if l := wait(t, d, "c_6"); l.EndedBy != EndUserHangup {
		t.Errorf("ended by %s", l.EndedBy)
	}
}

func TestDropAndReconnect(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		switch n {
		case 1:
			p.expect("hello")
			p.expect("answered")
			for {
				if _, _, err := p.read(); err != nil {
					return // the device dropped the socket
				}
			}
		case 2:
			if h := p.expect("hello"); h.State != "active" || h.CallID != "c_7" {
				t.Errorf("reconnect hello = %+v", h)
			}
			p.send(Msg{Type: "hangup", Reason: "completed"})
			p.expectClose()
		default:
			t.Errorf("unexpected socket %d", n)
		}
	})
	// TimeUnit 50ms: the first reconnect comes 50ms after the drop.
	d := startDevice(t, f, Options{TimeUnit: 50 * time.Millisecond, Script: Always(Attempt{DropWSAfter: 100 * time.Millisecond})})
	f.push(f.call("c_7", 1, 45))
	l := wait(t, d, "c_7")
	if l.Connects != 2 || l.Reconnects != 1 || l.EndedBy != EndRemote {
		t.Errorf("connects %d reconnects %d ended by %s errors %v", l.Connects, l.Reconnects, l.EndedBy, l.Errors)
	}
}

func TestHeartbeatAndDeadSocket(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		switch n {
		case 1:
			p.expect("hello")
			p.expect("answered")
			// The app pings on its own; then the server goes silent.
			for {
				m, _, err := p.read()
				if err != nil {
					return
				}
				if m.Type == "ping" {
					break
				}
			}
			for {
				if _, _, err := p.read(); err != nil {
					return
				}
			}
		case 2:
			if h := p.expect("hello"); h.State != "active" {
				t.Errorf("hello state %q", h.State)
			}
			p.send(Msg{Type: "hangup", Reason: "hangup_caller"})
			p.expectClose()
		}
	})
	// TimeUnit 5ms: ping every 50ms, dead after 150ms, reconnect after 5ms.
	d := startDevice(t, f, Options{TimeUnit: 5 * time.Millisecond})
	f.push(f.call("c_8", 1, 45))
	l := wait(t, d, "c_8")
	if l.Reconnects != 1 || l.EndReason != "hangup_caller" {
		t.Errorf("reconnects %d end reason %q", l.Reconnects, l.EndReason)
	}
}

func TestCancelPush(t *testing.T) {
	connected := make(chan struct{})
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		close(connected)
		p.expectClose()
	})
	d := startDevice(t, f, Options{Script: Always(Attempt{Action: Ignore})})
	f.push(f.call("c_9", 1, 45))
	<-connected
	f.push(push.Payload{V: 1, Type: "cancel", CallID: "c_9"})
	l := wait(t, d, "c_9")
	if !l.Cancelled || l.EndedBy != EndCancelled {
		t.Errorf("log = cancelled %v ended by %s", l.Cancelled, l.EndedBy)
	}
	// A cancel for a call the phone never saw is recorded too.
	f.push(push.Payload{V: 1, Type: "cancel", CallID: "c_none"})
	if l := wait(t, d, "c_none"); !l.Cancelled || l.EndedBy != EndCancelled || l.Payload.Type != "cancel" {
		t.Errorf("unknown cancel log = %+v", l)
	}
}

func TestRingCancel(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		p.send(Msg{Type: "ring_cancel", Reason: "superseded"})
		p.expectClose()
	})
	d := startDevice(t, f, Options{Script: Always(Attempt{Action: Ignore})})
	f.push(f.call("c_10", 2, 45))
	l := wait(t, d, "c_10")
	if l.EndedBy != EndRemote || l.EndReason != "superseded" || l.Attempt != 2 {
		t.Errorf("log = %+v", l)
	}
}

func TestRejectedUpgrade(t *testing.T) {
	f := newFakeServer(t, nil)
	f.reject.Store(http.StatusConflict)
	d := startDevice(t, f, Options{})
	f.push(f.call("c_11", 1, 45))
	l := wait(t, d, "c_11")
	if l.EndedBy != EndRejected || f.conns.Load() != 1 || len(l.Errors) != 1 || !strings.Contains(l.Errors[0], "409") {
		t.Errorf("log = %+v, upgrade tries %d", l, f.conns.Load())
	}
}

func TestRealtimePacing(t *testing.T) {
	clip := audio.Tone(440, 200, audio.MicRate, 0.5) // 10 frames
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		p.expect("answered")
		p.send(Msg{Type: "listen", Seq: 1, Cue: "none", MaxSeconds: 5})
		p.audioFrames(1)
		start := time.Now()
		p.audioFrames(9)
		if el := time.Since(start); el < 160*time.Millisecond || el > 400*time.Millisecond {
			t.Errorf("9 frames took %v, want about 180ms", el)
		}
		p.send(Msg{Type: "stop_listening", Seq: 1})
		p.send(Msg{Type: "hangup", Reason: "completed"})
		p.expectClose()
	})
	d := startDevice(t, f, Options{Realtime: true, Script: Always(Attempt{Mic: [][]byte{clip}})})
	f.push(f.call("c_12", 1, 45))
	if l := wait(t, d, "c_12"); len(l.Errors) != 0 {
		t.Errorf("errors %v", l.Errors)
	}
}

func TestProtocolViolationsRecorded(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		p.expect("answered")
		p.sendAudio(make([]byte, 100))                             // outside play_start/play_end
		p.send(Msg{Type: "play_start", Seq: 3, SampleRate: 16000}) // wrong rate
		p.sendAudio(make([]byte, 4801))                            // odd and too big
		p.send(Msg{Type: "play_end", Seq: 4})                      // wrong seq
		_ = p.c.Write(p.ctx, websocket.MessageText, []byte("not json"))
		p.send(Msg{Type: "hangup", Reason: "error"})
		p.expectClose()
	})
	d := startDevice(t, f, Options{})
	f.push(f.call("c_13", 1, 45))
	l := wait(t, d, "c_13")
	if len(l.Errors) != 5 {
		t.Errorf("errors = %q, want 5", l.Errors)
	}
}

func TestRetrySequence(t *testing.T) {
	f := newFakeServer(t, func(p *peer, n int) {
		h := p.expect("hello")
		switch h.Attempt {
		case 1:
			p.expect("ended")
		case 2:
			p.expect("answered")
			p.send(Msg{Type: "hangup", Reason: "completed"})
		}
		p.expectClose()
	})
	// TimeUnit 100ms: ring_timeout_s 3 rings for 300ms.
	d := startDevice(t, f, Options{TimeUnit: 100 * time.Millisecond, Script: Sequence(Attempt{Action: Ignore}, Attempt{Action: Answer})})
	start := time.Now()
	f.push(f.call("c_14", 1, 3))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if l, err := d.WaitAttempt(ctx, "c_14", 1, true); err != nil || l.EndedBy != EndRingTimeout {
		t.Fatalf("attempt 1 = %+v, %v", l, err)
	}
	if el := time.Since(start); el < 290*time.Millisecond || el > 2*time.Second {
		t.Errorf("scaled ring timeout after %v, want about 300ms", el)
	}
	f.push(f.call("c_14", 2, 1))
	l, err := d.WaitAttempt(ctx, "c_14", 2, true)
	if err != nil || l.EndedBy != EndRemote || l.AnsweredAt.IsZero() {
		t.Fatalf("attempt 2 = %+v, %v", l, err)
	}
	if calls := d.Calls(); len(calls) != 2 || calls[0].Attempt != 1 || calls[1].Attempt != 2 {
		t.Errorf("calls = %+v", calls)
	}
}

func TestStopWhileInCall(t *testing.T) {
	connected := make(chan struct{})
	f := newFakeServer(t, func(p *peer, n int) {
		p.expect("hello")
		p.expect("answered")
		p.send(Msg{Type: "listen", Seq: 1, Cue: "none", MaxSeconds: 60})
		p.audioFrames(1)
		close(connected)
		for {
			if _, _, err := p.read(); err != nil {
				return
			}
		}
	})
	opts := Options{Server: f.srv.URL, DeviceID: testDevice, DeviceSecret: testSecret, Realtime: true}
	d := New(opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	<-d.Ready()
	f.push(f.call("c_15", 1, 45))
	<-connected
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	calls := d.Calls()
	if len(calls) != 1 || !calls[0].Ended || calls[0].EndedBy != EndStopped {
		t.Errorf("calls = %+v", calls)
	}
}

func TestRunRefused(t *testing.T) {
	f := newFakeServer(t, nil)
	d := New(Options{Server: f.srv.URL, DeviceID: testDevice, DeviceSecret: "wrong"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := d.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("Run = %v", err)
	}
	if err := d.Run(ctx); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("second Run = %v", err)
	}
}

func TestSequenceAndSplit(t *testing.T) {
	s := Sequence(Attempt{Action: Ignore}, Attempt{Action: Decline})
	if s(1).Action != Ignore || s(2).Action != Decline || s(5).Action != Decline || s(0).Action != Ignore {
		t.Error("Sequence picks the wrong attempt")
	}
	if got := splitFrames(make([]byte, 1282)); len(got) != 3 || len(got[2]) != micFrameBytes {
		t.Errorf("splitFrames(1282): %d frames", len(got))
	}
	if got := splitFrames(make([]byte, 1281)); len(got) != 2 {
		t.Errorf("splitFrames(1281): %d frames, want the odd byte dropped", len(got))
	}
	if splitFrames(nil) != nil {
		t.Error("splitFrames(nil) != nil")
	}
}
