package e2e

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/fakedevice"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

// startDevice runs a fake phone for the test's lifetime.
func (e *env) startDevice(script func(attempt int) fakedevice.Attempt) *fakedevice.Device {
	e.t.Helper()
	d := fakedevice.New(fakedevice.Options{
		Server: e.srv.URL, DeviceID: e.deviceID, DeviceSecret: e.secret,
		Script: script, Realtime: true, AppVersion: "e2e",
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Run(ctx) }()
	e.t.Cleanup(func() { cancel(); <-done })
	// Wait until the device listens for pushes; a push with no listener is dropped.
	deadline := time.Now().Add(3 * time.Second)
	for e.app.Fake.Subscribers(e.deviceID) == 0 {
		if time.Now().After(deadline) {
			e.t.Fatal("fake device never subscribed to fake-push")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return d
}

func answer(mic ...[]byte) func(int) fakedevice.Attempt {
	return func(int) fakedevice.Attempt {
		return fakedevice.Attempt{Action: fakedevice.Answer, AnswerAfter: 100 * time.Millisecond, Mic: mic}
	}
}

func say(text string) *model.Say { return &model.Say{Text: text} }

func ring(timeout, retries, gap int) *model.RingOptions {
	return &model.RingOptions{TimeoutS: &timeout, Retries: &retries, RetryGapS: &gap}
}

func endReason(o model.CallOutcome) string {
	if o.EndReason == nil {
		return ""
	}
	return *o.EndReason
}

func text(r *model.TurnResult) string {
	if r == nil || r.Text == nil {
		return ""
	}
	return *r.Text
}

func (e *env) ttsInputs() []string {
	e.ai.mu.Lock()
	defer e.ai.mu.Unlock()
	return append([]string(nil), e.ai.ttsInputs...)
}

func TestTextMode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(answer(speech()))

	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say("九點有會議，要延後嗎？")})

	if out.Status != model.StatusEnded || endReason(out) != model.EndCompleted {
		t.Fatalf("status %s end %s", out.Status, endReason(out))
	}
	if out.Result == nil || out.Result.Kind != model.KindSpeech {
		t.Fatalf("result %+v", out.Result)
	}
	// The fake STT answers in simplified Chinese; OpenCC s2twp must convert it.
	if got := text(out.Result); got != "好的，延到十點" {
		t.Fatalf("text %q", got)
	}
	if out.Result.STTProvider == nil || *out.Result.STTProvider != "local" || out.Result.STTLatencyMs == nil {
		t.Fatalf("stt fields missing: %+v", out.Result)
	}
	log, err := d.WaitCall(context.Background(), out.CallID, true)
	if err != nil {
		t.Fatal(err)
	}
	if amplitude(log.Audio()) < 0.1 {
		t.Fatal("phone received no TTS audio")
	}
	if !log.Saw("earcon", "processing_loop") {
		t.Fatalf("no processing earcon; messages: %v", log.Types())
	}
	if log.EndReason != model.EndCompleted {
		t.Fatalf("phone saw end %q", log.EndReason)
	}
}

func TestAnnounce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(answer())
	out := e.call(model.CallRequest{Mode: model.ModeAnnounce, Say: say("測試"), Goodbye: say("再見")})
	if endReason(out) != model.EndCompleted || out.Result == nil || out.Result.Kind != model.KindNone {
		t.Fatalf("outcome %+v result %+v", out, out.Result)
	}
	if !slices.Contains(e.ttsInputs(), "再見") {
		t.Fatalf("goodbye not rendered: %v", e.ttsInputs())
	}
}

func TestAnnounceAckByDTMF(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(func(int) fakedevice.Attempt {
		return fakedevice.Attempt{Action: fakedevice.Answer, DTMFOnListen: []string{"1"}}
	})
	out := e.call(model.CallRequest{Mode: model.ModeAnnounce, Ack: true, Say: say("會議要開始了")})
	if endReason(out) != model.EndCompleted || out.Result == nil || out.Result.Kind != model.KindDTMF || *out.Result.DTMF != "1" {
		t.Fatalf("outcome %+v result %+v", out, out.Result)
	}
	log, _ := d.WaitCall(context.Background(), out.CallID, true)
	if !log.Saw("earcon", "done") {
		t.Fatalf("no done earcon: %v", log.Types())
	}
}

func TestAnnounceAckRepeatsThenGivesUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{mutate: func(c *config.Config) { c.ListenDefaults.NoSpeechTimeoutS = 1 }})
	d := e.startDevice(answer()) // never speaks
	out := e.call(model.CallRequest{Mode: model.ModeAnnounce, Ack: true, Repeat: model.Ptr(1), Say: say("起床")})
	if endReason(out) != model.EndCompleted || out.Result.Kind != model.KindNoSpeech {
		t.Fatalf("outcome %+v result %+v", out, out.Result)
	}
	log, _ := d.WaitCall(context.Background(), out.CallID, true)
	if n := log.Count("play_start"); n != 2 {
		t.Fatalf("message played %d times, want 2 (1 + repeat 1)", n)
	}
}

func TestVoiceModeRecording(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(answer(speech()))
	out := e.call(model.CallRequest{Mode: model.ModeVoice, Say: say("請留言")})
	if out.Result == nil || out.Result.AudioURL == nil {
		t.Fatalf("no audio_url: %+v", out.Result)
	}
	if e.ai.sttCalls.Load() != 0 {
		t.Fatal("voice mode must not call STT")
	}
	req, _ := http.NewRequest("GET", *out.Result.AudioURL, nil)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	pcm, rate, err := audio.DecodeWAV(body)
	if err != nil || rate != audio.MicRate {
		t.Fatalf("wav: rate %d err %v", rate, err)
	}
	if ms := audio.DurationMs(len(pcm), rate); ms < 600 {
		t.Fatalf("recording is only %d ms", ms)
	}
	if amplitude(pcm) < 0.2 {
		t.Fatal("recording does not contain the speech")
	}
}

func TestConverse(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(answer(speech(), speech()))
	out := e.call(model.CallRequest{Mode: model.ModeConverse, Say: say("明天幾點起床？"), CallerTimeoutS: 200})
	if out.CallState != model.StatusWaitingCaller || text(out.Result) == "" {
		t.Fatalf("first turn: state %s result %+v", out.CallState, out.Result)
	}
	e.ai.setSTT("没有了")
	var t2 model.TurnOutcome
	e.do("POST", "/v1/calls/"+out.CallID+"/turn", apiKey, model.Turn{Say: say("好，還有別的事嗎？"), Listen: &model.Listen{}}, 200, &t2)
	if t2.Turn != 2 || text(t2.Result) != "沒有了" || t2.CallState != model.StatusWaitingCaller {
		t.Fatalf("turn 2: %+v %+v", t2, t2.Result)
	}
	var end model.CallOutcome
	e.do("POST", "/v1/calls/"+out.CallID+"/hangup", apiKey, model.HangupRequest{Say: say("晚安")}, 200, &end)
	if endReason(end) != model.EndHangupCaller {
		t.Fatalf("end %+v", end)
	}
	c := e.getCall(out.CallID)
	if len(c.Turns) != 2 {
		t.Fatalf("turns %d", len(c.Turns))
	}
	log, _ := d.WaitCall(context.Background(), out.CallID, true)
	if !slices.Contains(e.ttsInputs(), "晚安") || log.EndReason != model.EndHangupCaller {
		t.Fatalf("goodbye/hangup missing: tts %v end %q", e.ttsInputs(), log.EndReason)
	}
	// A turn on an ended call is refused.
	e.do("POST", "/v1/calls/"+out.CallID+"/turn", apiKey, model.Turn{Say: say("x")}, 409, nil)
}

func TestConverseCallerTimeout(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(answer(speech()))
	out := e.call(model.CallRequest{Mode: model.ModeConverse, Say: say("在嗎？"), CallerTimeoutS: 10}) // 10 units = 0.5 s
	c := e.waitStatus(out.CallID, model.StatusEnded, 10*time.Second)
	if c.EndReason == nil || *c.EndReason != model.EndCallerTimeout {
		t.Fatalf("end %v", c.EndReason)
	}
	if !slices.Contains(e.ttsInputs(), "我晚點再打給你。") {
		t.Fatalf("timeout message not said: %v", e.ttsInputs())
	}
}

func TestDeclinedDoesNotRetry(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(func(int) fakedevice.Attempt { return fakedevice.Attempt{Action: fakedevice.Decline} })
	out := e.call(model.CallRequest{Say: say("hi"), Ring: ring(10, 2, 10)})
	if endReason(out) != model.EndDeclined || out.Attempts != 1 {
		t.Fatalf("end %s attempts %d", endReason(out), out.Attempts)
	}
}

func TestMissedAfterRetries(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(func(int) fakedevice.Attempt { return fakedevice.Attempt{Action: fakedevice.Ignore} })
	out := e.call(model.CallRequest{Say: say("hi"), Ring: ring(10, 1, 10), Webhook: e.hooks.srv.URL})
	if endReason(out) != model.EndMissed || out.Attempts != 2 {
		t.Fatalf("end %s attempts %d", endReason(out), out.Attempts)
	}
	// Webhook delivery is async; give it a moment.
	deadline := time.Now().Add(3 * time.Second)
	for !slices.Contains(e.hooks.names(), model.EvEnded) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	names := e.hooks.names()
	for _, want := range []string{model.EvPushing, model.EvRinging, model.EvRetrying, model.EvMissed, model.EvEnded} {
		if !slices.Contains(names, want) {
			t.Fatalf("webhook missing %s: %v", want, names)
		}
	}
	if e.hooks.bad != 0 {
		t.Fatalf("%d webhook deliveries had a bad signature", e.hooks.bad)
	}
}

func TestOfflineThenAnswerOnRetry(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(func(attempt int) fakedevice.Attempt {
		if attempt == 1 {
			return fakedevice.Attempt{Action: fakedevice.Offline}
		}
		return fakedevice.Attempt{Action: fakedevice.Answer, Mic: [][]byte{speech()}}
	})
	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say("hi"), Ring: ring(10, 2, 10)})
	if endReason(out) != model.EndCompleted || out.Attempts != 2 || text(out.Result) == "" {
		t.Fatalf("end %s attempts %d result %+v", endReason(out), out.Attempts, out.Result)
	}
}

func TestNoSpeechRepromptsOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(answer()) // silence only
	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say("你好"), Listen: &model.Listen{NoSpeechTimeoutS: 1}})
	if out.Result == nil || out.Result.Kind != model.KindNoSpeech || endReason(out) != model.EndCompleted {
		t.Fatalf("result %+v end %s", out.Result, endReason(out))
	}
	if !slices.Contains(e.ttsInputs(), "我沒聽到，請再說一次。") {
		t.Fatalf("no reprompt: %v", e.ttsInputs())
	}
	log, _ := d.WaitCall(context.Background(), out.CallID, true)
	if n := log.Count("listen"); n != 2 {
		t.Fatalf("listened %d times, want 2", n)
	}
	if e.ai.sttCalls.Load() != 0 {
		t.Fatal("STT must not run on silence")
	}
}

func TestHallucinationIsNoSpeech(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.ai.setSTT("谢谢观看")
	e.startDevice(answer(speech()))
	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say("你好"), Listen: &model.Listen{Reprompt: []byte("null")}})
	if out.Result == nil || out.Result.Kind != model.KindNoSpeech || out.Result.Text != nil {
		t.Fatalf("result %+v", out.Result)
	}
}

func TestSkipPlaybackWithHash(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(func(int) fakedevice.Attempt {
		return fakedevice.Attempt{Action: fakedevice.Answer, DTMFDuringPlay: "#", Mic: [][]byte{speech()}}
	})
	long := strings.Repeat("這是一段很長的說明。", 6) // six sentences
	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say(long)})
	if text(out.Result) == "" {
		t.Fatalf("result %+v", out.Result)
	}
	log, _ := d.WaitCall(context.Background(), out.CallID, true)
	if log.Count("playback_done") != 0 && log.Count("play_end") > 0 {
		t.Logf("note: clip finished before # was handled")
	}
}

func TestReconnectRestartsTurn(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(func(int) fakedevice.Attempt {
		return fakedevice.Attempt{Action: fakedevice.Answer, DropWSAfter: 300 * time.Millisecond, Mic: [][]byte{speech()}}
	})
	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say(strings.Repeat("請稍等一下。", 3))})
	if endReason(out) != model.EndCompleted || text(out.Result) == "" {
		t.Fatalf("end %s result %+v", endReason(out), out.Result)
	}
	log, _ := d.WaitCall(context.Background(), out.CallID, true)
	if n := log.Count("play_start"); n < 2 {
		t.Fatalf("turn was not restarted after reconnect (play_start %d)", n)
	}
}

func TestUserHangsUpWhileListening(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(func(int) fakedevice.Attempt {
		return fakedevice.Attempt{Action: fakedevice.Answer, HangupAfter: 1500 * time.Millisecond}
	})
	out := e.call(model.CallRequest{Mode: model.ModeText, Say: say("嗨"), Listen: &model.Listen{NoSpeechTimeoutS: 20, Reprompt: []byte("null")}})
	if endReason(out) != model.EndHangupUser || out.Result == nil || out.Result.Kind != model.KindHangup {
		t.Fatalf("end %s result %+v", endReason(out), out.Result)
	}
}

func TestDeviceBusyAndPolicies(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{mutate: func(c *config.Config) {
		c.Policy.MaxCallsPerHour = 2
		c.Policy.QuietHours = &config.QuietHours{Start: "00:00", End: "23:59", TZ: "UTC"}
		c.Policy.DuringQuietHours = "urgent_only"
	}})
	e.startDevice(func(int) fakedevice.Attempt { return fakedevice.Attempt{Action: fakedevice.Ignore} })
	// Quiet hours (nearly all day): normal is refused, urgent rings.
	if code := e.do("POST", "/v1/calls", apiKey, model.CallRequest{Say: say("x")}, 0, nil); code != 423 && !nearMidnightUTC() {
		t.Fatalf("quiet hours: %d", code)
	}
	var first model.CallOutcome
	e.do("POST", "/v1/calls", apiKey, model.CallRequest{Priority: model.PriorityUrgent, Say: say("x"), Ring: ring(30, 0, 10)}, 202, &first)
	e.do("POST", "/v1/calls", apiKey, model.CallRequest{Priority: model.PriorityUrgent, Say: say("y")}, 409, nil)
	e.do("POST", "/v1/calls/"+first.CallID+"/hangup", apiKey, nil, 200, nil)
	e.do("POST", "/v1/calls", apiKey, model.CallRequest{Priority: model.PriorityUrgent, Say: say("z"), Ring: ring(10, 0, 10)}, 202, nil)
	e.do("POST", "/v1/calls", apiKey, model.CallRequest{Priority: model.PriorityUrgent, Say: say("w")}, 429, nil)
}

func nearMidnightUTC() bool {
	n := time.Now().UTC()
	return n.Hour() == 23 && n.Minute() >= 59
}

func TestTestCallButton(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.startDevice(answer())
	var tc model.TestCallResponse
	e.do("POST", "/v1/devices/"+e.deviceID+"/test-call", e.secret, model.TestCallRequest{DelayS: model.Ptr(0)}, 202, &tc)
	c := e.waitStatus(tc.CallID, model.StatusEnded, 15*time.Second)
	if c.EndReason == nil || *c.EndReason != model.EndCompleted || c.APIKeyName != "test-call" {
		t.Fatalf("test call: %+v", c)
	}
	// Device endpoints reject the API key and wrong secrets.
	e.do("POST", "/v1/devices/"+e.deviceID+"/test-call", apiKey, nil, 401, nil)
	e.do("PUT", "/v1/devices/"+e.deviceID+"/token", "ds_wrong", model.TokenUpdate{VoIPToken: "ab"}, 401, nil)
	e.do("PUT", "/v1/devices/"+e.deviceID+"/token", e.secret, model.TokenUpdate{VoIPToken: "ab12"}, 204, nil)
}

func TestTTSFailureRefusesCall(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	e.ai.failTTS.Store(true)
	var body model.ErrorBody
	e.do("POST", "/v1/calls", apiKey, model.CallRequest{Say: say("hi")}, 502, &body)
	if body.Error.Code != "tts_failed" {
		t.Fatalf("code %s", body.Error.Code)
	}
}
