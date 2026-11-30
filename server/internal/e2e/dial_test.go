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

func TestDialAgentConversation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{withAgent: true})
	e.ai.sttQueue = []string{"明天天气如何", "好，再见"}
	e.ai.chat = func([]map[string]string) []string { return []string{"明天", "會下雨。", "記得帶傘！"} }
	d := e.startDevice(answer())

	var agents model.AgentList
	e.do("GET", "/v1/devices/"+e.deviceID+"/agents", e.secret, nil, 200, &agents)
	if len(agents.Agents) != 1 || agents.Agents[0].ID != "hermes" || agents.Agents[0].Name != "Hermes" {
		t.Fatalf("agents: %+v", agents)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	id, err := d.Dial(ctx, "Hermes", fakedevice.Attempt{Mic: [][]byte{speech(), speech()}})
	if err != nil {
		t.Fatal(err)
	}
	c := e.waitStatus(id, model.StatusEnded, 40*time.Second)
	if c.Mode != model.ModeInbound || c.EndReason == nil || *c.EndReason != model.EndHangupUser {
		t.Fatalf("call: mode %s end %v", c.Mode, c.EndReason)
	}
	// Greeting, the streamed answer sentence by sentence, then the farewell.
	tts := e.ttsInputs()
	for _, want := range []string{"你好，我是Hermes，請說。", "明天會下雨。", "記得帶傘！", "好，再見。"} {
		if !slices.Contains(tts, want) {
			t.Fatalf("TTS never said %q: %v", want, tts)
		}
	}
	if len(c.Turns) != 2 || c.Turns[0].Say.Text != "你好，我是Hermes，請說。" || text(c.Turns[0].Result) != "明天天氣如何" ||
		c.Turns[1].Say.Text != "明天會下雨。記得帶傘！" || text(c.Turns[1].Result) != "好，再見" {
		t.Fatalf("turns: %+v", c.Turns)
	}
	e.ai.mu.Lock()
	reqs := e.ai.chatReqs
	e.ai.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("the goodbye must not reach the agent; %d chat requests", len(reqs))
	}
	if m := reqs[0]; len(m) != 2 || m[0]["role"] != "system" || !strings.Contains(m[0]["content"], "電話") || m[1]["content"] != "明天天氣如何" {
		t.Fatalf("chat request: %v", m)
	}
}

func TestDialAgentHangsUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOpts{withAgent: true})
	e.ai.sttQueue = []string{"幫我設七點的鬧鐘", "謝謝你的幫忙喔"}
	e.ai.chat = func(m []map[string]string) []string {
		if len(m) == 2 {
			return []string{"好，", "設好了。"}
		}
		return []string{"不客氣，晚安。", "[[hangup]]"}
	}
	d := e.startDevice(answer())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	id, err := d.Dial(ctx, "hermes", fakedevice.Attempt{Mic: [][]byte{speech(), speech()}})
	if err != nil {
		t.Fatal(err)
	}
	c := e.waitStatus(id, model.StatusEnded, 40*time.Second)
	if c.EndReason == nil || *c.EndReason != model.EndCompleted {
		t.Fatalf("end %v", c.EndReason)
	}
	e.ai.mu.Lock()
	reqs := e.ai.chatReqs
	e.ai.mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("%d chat requests", len(reqs))
	}
	// The second request carries the history.
	h := reqs[1]
	if len(h) != 4 || h[1]["content"] != "幫我設七點的鬧鐘" || h[2]["role"] != "assistant" || h[2]["content"] != "好，設好了。" || h[3]["content"] != "謝謝你的幫忙喔" {
		t.Fatalf("history: %v", h)
	}
	for _, s := range e.ttsInputs() {
		if strings.Contains(s, "[[hangup]]") {
			t.Fatalf("hangup marker was spoken: %q", s)
		}
	}
	if !slices.Contains(e.ttsInputs(), "不客氣，晚安。") {
		t.Fatalf("last answer not spoken: %v", e.ttsInputs())
	}

	// Unknown agents are refused.
	e.do("POST", "/v1/devices/"+e.deviceID+"/dial", e.secret, model.DialRequest{Agent: "nobody"}, 404, nil)
}
