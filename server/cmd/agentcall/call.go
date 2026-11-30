package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/client"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

func init() {
	register("call", `Call the phone and print the answer: agentcall call --say "…"`, runCall)
}

// apiFlags are the --server and --api-key flags of the API commands. Empty
// values fall back to AGENTCALL_URL and AGENTCALL_API_KEY after parsing (not as
// flag defaults, so -h never prints the key).
type apiFlags struct{ server, key *string }

func addAPIFlags(fs *flag.FlagSet) apiFlags {
	return apiFlags{
		server: fs.String("server", "", "agentcall server URL (default $AGENTCALL_URL)"),
		key:    fs.String("api-key", "", "caller API key (default $AGENTCALL_API_KEY)"),
	}
}

func (a apiFlags) client() (*client.Client, error) {
	server, key := *a.server, *a.key
	if server == "" {
		server = os.Getenv("AGENTCALL_URL")
	}
	if key == "" {
		key = os.Getenv("AGENTCALL_API_KEY")
	}
	if server == "" {
		return nil, errors.New("no server: pass --server or set AGENTCALL_URL")
	}
	if key == "" {
		return nil, errors.New("no API key: pass --api-key or set AGENTCALL_API_KEY")
	}
	c := client.New(server, key)
	c.UserAgent = "agentcall-cli/" + version
	return c, nil
}

// signalContext is canceled on Ctrl-C or SIGTERM.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func runCall(args []string) int {
	ctx, stop := signalContext()
	defer stop()
	return callMain(ctx, args, os.Stdout, os.Stderr)
}

// callMain is agentcall call. Exit codes: 0 answered (any end after an answer),
// 2 missed or push_failed, 3 declined, 1 error or anything else, 64 usage.
func callMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("call", flag.ContinueOnError)
	fs.SetOutput(stderr)
	api := addAPIFlags(fs)
	say := fs.String("say", "", "what to say (required)")
	expect := fs.String("expect", "text", "what you want back: none | ack | text | voice")
	mode := fs.String("mode", "", "announce | voice | text | converse (wins over the mode --expect picks)")
	device := fs.String("device", "", "device name or id (default: the server's default_device)")
	caller := fs.String("caller", "", "caller name on the call screen")
	urgent := fs.Bool("urgent", false, "urgent priority (wake-up escalation)")
	asJSON := fs.Bool("json", false, "print the whole call as JSON")
	waitS := fs.Int("wait-s", 300, "stop waiting after this many seconds")
	if err := fs.Parse(args); err != nil {
		return 64
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 64
	}
	if *say == "" {
		fmt.Fprintln(stderr, "--say is required")
		return 64
	}
	if *waitS <= 0 {
		fmt.Fprintln(stderr, "--wait-s must be positive")
		return 64
	}
	req := model.CallRequest{Say: &model.Say{Text: *say}, Device: *device, CallerName: *caller}
	if *urgent {
		req.Priority = model.PriorityUrgent
	}
	if err := client.ApplyExpect(&req, *expect, *mode); err != nil {
		fmt.Fprintln(stderr, err)
		return 64
	}
	cl, err := api.client()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 64
	}

	deadline := time.Now().Add(time.Duration(*waitS) * time.Second)
	out, err := cl.StartCall(ctx, req, false, 0)
	if err != nil {
		fmt.Fprintln(stderr, "agentcall call:", err)
		return 1
	}
	fmt.Fprintf(stderr, "call %s: %s\n", out.CallID, out.Status)

	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	w := &callWatcher{cl: cl, id: out.CallID, log: stderr}
	settled := w.follow(waitCtx)

	// Final state, with a fresh context so Ctrl-C still gets an answer.
	fctx, fcancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer fcancel()
	interrupted := ctx.Err() != nil
	if interrupted {
		fmt.Fprintln(stderr, "interrupted: hanging up")
		if _, err := cl.Hangup(fctx, out.CallID, nil); err != nil {
			fmt.Fprintln(stderr, "hangup:", err)
		}
	}
	call, err := cl.GetCall(fctx, out.CallID)
	if err != nil {
		fmt.Fprintln(stderr, "agentcall call:", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(call)
	} else {
		printCall(stdout, call)
	}
	switch {
	case interrupted:
		return 1
	case !settled:
		fmt.Fprintf(stderr, "gave up after %ds; the call is still %s\n", *waitS, call.Status)
		return 1
	case call.Status == model.StatusWaitingCaller:
		fmt.Fprintf(stderr, "the call waits for the next turn: POST /v1/calls/%s/turn or /hangup\n", call.CallID)
	}
	return callExitCode(call, w.answered)
}

// callExitCode maps a settled call to the exit code of agentcall call.
func callExitCode(c *model.Call, sawAnswer bool) int {
	if c.AnsweredAt != nil || sawAnswer {
		return 0
	}
	if c.EndReason == nil {
		return 1
	}
	switch *c.EndReason {
	case model.EndMissed, model.EndPushFailed:
		return 2
	case model.EndDeclined:
		return 3
	}
	return 1
}

// printCall prints the outcome as "key: value" lines.
func printCall(w io.Writer, c *model.Call) {
	fmt.Fprintf(w, "call_id: %s\nstatus: %s\n", c.CallID, c.Status)
	if c.EndReason != nil {
		fmt.Fprintf(w, "end_reason: %s\n", *c.EndReason)
	}
	r := lastResult(c)
	if r == nil {
		return
	}
	fmt.Fprintf(w, "result: %s\n", r.Kind)
	for _, kv := range []struct {
		k string
		v *string
	}{{"text", r.Text}, {"dtmf", r.DTMF}, {"audio_url", r.AudioURL}} {
		if kv.v != nil && *kv.v != "" {
			fmt.Fprintf(w, "%s: %s\n", kv.k, *kv.v)
		}
	}
	if r.Error != "" {
		fmt.Fprintf(w, "error: %s\n", r.Error)
	}
}

// lastResult picks the last turn result that heard something, else the last
// result at all.
func lastResult(c *model.Call) *model.TurnResult {
	var fallback *model.TurnResult
	for i := len(c.Turns) - 1; i >= 0; i-- {
		r := c.Turns[i].Result
		if r == nil {
			continue
		}
		if r.Kind != model.KindNone {
			return r
		}
		if fallback == nil {
			fallback = r
		}
	}
	return fallback
}

// callWatcher follows a call and prints progress lines.
type callWatcher struct {
	cl       *client.Client
	id       string
	log      io.Writer
	answered bool
	status   string
}

// follow returns true once the call ended or waits for the caller, false when
// ctx ended first. It reads the SSE stream and polls GET every second when
// the stream breaks.
func (w *callWatcher) follow(ctx context.Context) bool {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	evs, errc := w.cl.Events(sctx, w.id)
	for ev := range evs {
		w.progress(ev)
		if ev.Event == model.EvEnded || ev.Event == model.EvWaitingCaller {
			return true
		}
	}
	err := <-errc
	if ctx.Err() != nil {
		return false
	}
	fmt.Fprintf(w.log, "event stream unavailable (%v); polling\n", err)
	return w.poll(ctx)
}

func (w *callWatcher) poll(ctx context.Context) bool {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		c, err := w.cl.GetCall(ctx, w.id)
		switch {
		case err == nil:
			if c.AnsweredAt != nil {
				w.answered = true
			}
			if c.Status != w.status {
				w.status = c.Status
				fmt.Fprintln(w.log, c.Status)
			}
			if c.Status == model.StatusEnded || c.Status == model.StatusWaitingCaller {
				return true
			}
		case ctx.Err() == nil:
			fmt.Fprintln(w.log, "poll:", err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
}

func (w *callWatcher) progress(ev model.Event) {
	field := func(k string) string {
		s, _ := ev.Fields[k].(string)
		return s
	}
	var line string
	switch ev.Event {
	case model.EvPushing:
		line = fmt.Sprintf("pushing (attempt %d)…", ev.Attempt)
	case model.EvRinging:
		line = "ringing…"
	case model.EvAnswered:
		w.answered = true
		line = "answered"
	case model.EvDeclined:
		line = "declined"
	case model.EvRetrying:
		line = "no answer; retrying"
		if t, err := time.Parse(time.RFC3339, field("next_attempt_at")); err == nil {
			line += " at " + t.Local().Format("15:04:05")
		}
	case model.EvEscalated:
		line = "escalated"
		if ch := field("channel"); ch != "" {
			line += " via " + ch
		}
	case model.EvMissed:
		line = "missed"
	case model.EvWaitingCaller:
		line = "waiting for the next turn"
	case model.EvPlaying:
		line = "speaking…"
	case model.EvListening:
		line = "listening…"
	case model.EvSpeechStarted:
		line = "hearing speech…"
	case model.EvSpeechEnded:
		return
	case model.EvProcessing:
		line = "transcribing…"
	case model.EvResult:
		line = "result: " + describeEventResult(ev.Fields["result"])
	case model.EvEnded:
		line = "ended: " + field("end_reason")
	default:
		line = ev.Event
	}
	fmt.Fprintln(w.log, line)
}

func describeEventResult(v any) string {
	b, err := json.Marshal(v)
	if err != nil || v == nil {
		return "none"
	}
	var r model.TurnResult
	if json.Unmarshal(b, &r) != nil {
		return "?"
	}
	switch {
	case r.Text != nil && *r.Text != "":
		return fmt.Sprintf("%s %q", r.Kind, *r.Text)
	case r.DTMF != nil && *r.DTMF != "":
		return fmt.Sprintf("%s %q", r.Kind, *r.DTMF)
	case r.AudioURL != nil && *r.AudioURL != "":
		return r.Kind + " " + *r.AudioURL
	}
	return r.Kind
}
