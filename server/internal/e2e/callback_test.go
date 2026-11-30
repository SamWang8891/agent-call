package e2e

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/fakedevice"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

func TestCallbackPlaysMissedCalls(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{})
	d := e.startDevice(func(int) fakedevice.Attempt { return fakedevice.Attempt{Action: fakedevice.Ignore} })

	// Two missed calls: a question (text) and a plain announcement.
	q := e.call(model.CallRequest{Mode: model.ModeText, CallerName: "Hermes", Say: say("要延後會議嗎？"),
		Ring: ring(10, 0, 10), Webhook: e.hooks.srv.URL, Metadata: map[string]any{"event_id": "e1"}})
	a := e.call(model.CallRequest{Mode: model.ModeAnnounce, CallerName: "行事曆", Say: say("十分鐘後開會。"), Ring: ring(10, 0, 10),
		CallbackIntro: "{caller}在{ago}提醒你："})
	for _, o := range []model.CallOutcome{q, a} {
		if endReason(o) != model.EndMissed {
			t.Fatalf("setup: %s ended %s", o.CallID, endReason(o))
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cbID, err := d.Callback(ctx, fakedevice.Attempt{Mic: [][]byte{speech()}})
	if err != nil {
		t.Fatal(err)
	}
	cb := e.waitStatus(cbID, model.StatusEnded, 30*time.Second)
	if cb.Mode != model.ModeCallback || cb.EndReason == nil || *cb.EndReason != model.EndCompleted || len(cb.Turns) != 2 {
		t.Fatalf("callback call: mode %s end %v turns %d", cb.Mode, cb.EndReason, len(cb.Turns))
	}

	// The intro is said in front of each message, in its own template.
	inputs := strings.Join(e.ttsInputs(), "|")
	if !strings.Contains(inputs, "Hermes打來的電話：要延後會議嗎？") || !strings.Contains(inputs, "行事曆在剛剛提醒你：十分鐘後開會。") {
		t.Fatalf("intros missing: %s", inputs)
	}
	if !strings.Contains(inputs, "以上是全部的未接來電。") {
		t.Fatalf("outro missing: %s", inputs)
	}

	// The question's answer reaches the original call; the announcement has none.
	qc := e.getCall(q.CallID)
	if qc.CalledBackAt == nil || qc.CallbackResult == nil || text(qc.CallbackResult) != "好的，延到十點" {
		t.Fatalf("question after callback: %+v", qc)
	}
	ac := e.getCall(a.CallID)
	if ac.CalledBackAt == nil || ac.CallbackResult != nil {
		t.Fatalf("announcement after callback: at %v result %+v", ac.CalledBackAt, ac.CallbackResult)
	}

	// The original caller's webhook gets call.callback with the answer.
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(e.hooks.names(), model.EvCallback) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	e.hooks.mu.Lock()
	var got *model.Event
	for i := range e.hooks.events {
		if e.hooks.events[i].Event == model.EvCallback {
			got = &e.hooks.events[i]
		}
	}
	e.hooks.mu.Unlock()
	if got == nil || got.CallID != q.CallID || got.Metadata["event_id"] != "e1" || got.Fields["callback_call_id"] != cbID {
		t.Fatalf("webhook call.callback: %+v", got)
	}

	// Nothing left: a second callback says so and hangs up.
	cb2, err := d.Callback(ctx, fakedevice.Attempt{})
	if err != nil {
		t.Fatal(err)
	}
	e.waitStatus(cb2, model.StatusEnded, 20*time.Second)
	if !slices.Contains(e.ttsInputs(), "目前沒有未接來電。") {
		t.Fatalf("no 'none' message: %v", e.ttsInputs())
	}
}
