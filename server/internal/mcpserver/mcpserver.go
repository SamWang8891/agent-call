// Package mcpserver exposes agentcall as MCP tools (plan §11.1): call_user,
// call_turn, call_hangup and call_status. `agentcall mcp` serves it over stdio
// with the REST client as Backend; the server can serve the same tools on
// its /mcp endpoint with the call engine as Backend.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SamWang8891/agent-call/server/internal/client"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

// Backend is what the tools need. *client.Client implements it.
type Backend interface {
	StartCall(ctx context.Context, req model.CallRequest, wait bool, waitS int) (*model.CallOutcome, error)
	Turn(ctx context.Context, callID string, t model.Turn, async bool, waitS int) (*model.TurnOutcome, error)
	Hangup(ctx context.Context, callID string, say *model.Say) (*model.CallOutcome, error)
	GetCall(ctx context.Context, callID string) (*model.Call, error)
}

// WaitS is how long call_user and call_turn block for a result.
const WaitS = 300

const instructions = `agentcall phones the user: their iPhone rings with a native incoming call, ` +
	`your message is spoken aloud, and their spoken answer comes back as text or audio. ` +
	`Use call_user to start a call. Messages are read by text-to-speech: one or two short, ` +
	`conversational sentences, no URLs, code, long digit strings or markdown. With keep_open=true ` +
	`answer every result with call_turn or call_hangup within caller_timeout_s (default 90 s). ` +
	`Use priority=urgent only to wake someone up or for a real emergency.`

const messageRules = "It is spoken aloud by text-to-speech: write one or two short, conversational sentences " +
	"in the user's language. No URLs, code, long digit strings, lists or markdown."

// CallOutput is returned by call_user and call_hangup.
type CallOutput struct {
	CallID    string            `json:"call_id" jsonschema:"call id, pass it to call_turn, call_hangup and call_status"`
	Status    string            `json:"status" jsonschema:"call status; ended when the call is over"`
	CallState string            `json:"call_state,omitempty" jsonschema:"sub-state while active; waiting_caller means it waits for your call_turn or call_hangup"`
	EndReason *string           `json:"end_reason" jsonschema:"why the call ended (completed, hangup_user, hangup_caller, declined, missed, push_failed, caller_timeout, error); null while it is in progress"`
	Attempts  int               `json:"attempts" jsonschema:"how many times the phone was rung"`
	Turn      int               `json:"turn,omitempty" jsonschema:"1-based index of the turn the result belongs to"`
	Result    *model.TurnResult `json:"result" jsonschema:"what the user answered; null when no turn finished"`
}

// TurnOutput is returned by call_turn.
type TurnOutput struct {
	CallID    string            `json:"call_id"`
	Turn      int               `json:"turn" jsonschema:"1-based index of this turn"`
	Result    *model.TurnResult `json:"result" jsonschema:"what the user answered; null when the turn did not finish in time"`
	CallState string            `json:"call_state" jsonschema:"waiting_caller (send the next call_turn or call_hangup) or ended"`
}

// StatusOutput is returned by call_status.
type StatusOutput struct {
	CallID     string         `json:"call_id"`
	DeviceID   string         `json:"device_id"`
	DeviceName string         `json:"device_name,omitempty"`
	CallerName string         `json:"caller_name,omitempty"`
	Mode       string         `json:"mode"`
	Priority   string         `json:"priority"`
	Status     string         `json:"status"`
	EndReason  *string        `json:"end_reason"`
	Attempts   int            `json:"attempts"`
	CreatedAt  time.Time      `json:"created_at"`
	AnsweredAt *time.Time     `json:"answered_at"`
	EndedAt    *time.Time     `json:"ended_at"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	Turns      []StatusTurn   `json:"turns"`
}

// StatusTurn is one turn in StatusOutput.
type StatusTurn struct {
	Turn      int               `json:"turn"`
	Said      string            `json:"said,omitempty" jsonschema:"text spoken in this turn"`
	Result    *model.TurnResult `json:"result"`
	StartedAt time.Time         `json:"started_at"`
	EndedAt   *time.Time        `json:"ended_at"`
}

type callUserIn struct {
	Message    string `json:"message"`
	Expect     string `json:"expect,omitempty"`
	KeepOpen   bool   `json:"keep_open,omitempty"`
	Priority   string `json:"priority,omitempty"`
	Device     string `json:"device,omitempty"`
	CallerName string `json:"caller_name,omitempty"`
}

type callTurnIn struct {
	CallID  string `json:"call_id"`
	Message string `json:"message,omitempty"`
	Expect  string `json:"expect,omitempty"`
}

type callHangupIn struct {
	CallID  string `json:"call_id"`
	Message string `json:"message,omitempty"`
}

type callStatusIn struct {
	CallID string `json:"call_id"`
}

type schema = map[string]any

func str(desc string, extra ...any) schema {
	s := schema{"type": "string", "description": desc}
	for i := 0; i+1 < len(extra); i += 2 {
		s[extra[i].(string)] = extra[i+1]
	}
	return s
}

func object(required []string, props schema) schema {
	return schema{"type": "object", "properties": props, "required": required}
}

var callIDProp = str("The call_id returned by call_user.", "minLength", 1)

// NewServer returns an MCP server with the four agentcall tools.
func NewServer(b Backend, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "agentcall", Title: "agentcall phone calls", Version: version},
		&mcp.ServerOptions{Instructions: instructions})
	h := handlers{b: b}

	mcp.AddTool(s, &mcp.Tool{
		Name:  "call_user",
		Title: "Phone the user",
		Description: "Phone the user: their iPhone rings with a native incoming call (even when locked). When they " +
			"answer, `message` is spoken and, depending on `expect`, their reply is captured. Blocks until the " +
			"first reply arrives or the call ends (up to 5 minutes), then returns call_id, status, end_reason and result.\n\n" +
			"Rules:\n" +
			"- `message` is spoken aloud: one or two short, conversational sentences. No URLs, code, long digit strings or markdown.\n" +
			"- expect: none = just say it and hang up; ack = say it and wait for a confirmation (any speech or key 1), " +
			"repeating it if needed; text = ask and return what the user said as text (default); voice = return a recording (audio_url) instead of text.\n" +
			"- keep_open=true keeps the call open for a conversation (expect text or voice). After each answer the user " +
			"hears a processing sound; you must call call_turn or call_hangup within caller_timeout_s (default 90 s), " +
			"or the call ends by itself.\n" +
			"- Use priority=urgent only to wake someone up or for a real emergency.\n" +
			"- When nobody answers, status is ended and end_reason is missed, declined or push_failed; result is null.",
		InputSchema: object([]string{"message"}, schema{
			"message":     str("What to say. "+messageRules, "minLength", 1, "maxLength", 2000),
			"expect":      str("What you want back: none, ack, text (default) or voice.", "enum", []string{"none", "ack", "text", "voice"}, "default", "text"),
			"keep_open":   schema{"type": "boolean", "default": false, "description": "Keep the call open for more turns (converse). Then reply with call_turn or call_hangup within caller_timeout_s (default 90 s)."},
			"priority":    str("normal (default) or urgent. urgent only to wake someone up or for a real emergency.", "enum", []string{"normal", "urgent"}),
			"device":      str("Device name or id; omit for the default device."),
			"caller_name": str("Name shown on the incoming call screen.", "maxLength", 60),
		}),
		Annotations: &mcp.ToolAnnotations{Title: "Phone the user", OpenWorldHint: model.Ptr(true), DestructiveHint: model.Ptr(false)},
	}, h.callUser)

	mcp.AddTool(s, &mcp.Tool{
		Name:  "call_turn",
		Title: "Say the next thing in an open call",
		Description: "Continue a call started with call_user(keep_open=true) while it waits for you (call_state " +
			"waiting_caller): speak `message`, then listen per `expect`, and block until the user answered " +
			"(up to 5 minutes). Returns result and call_state.\n\n" +
			"Rules:\n" +
			"- `message` is spoken aloud: one or two short, conversational sentences. No URLs, code, long digit strings or markdown.\n" +
			"- expect: text (default) returns what the user said as text; voice returns a recording; none only speaks " +
			"and the call waits for you again.\n" +
			"- While call_state is waiting_caller the user hears a processing sound; call call_turn or call_hangup " +
			"within caller_timeout_s (default 90 s), or the call ends by itself.",
		InputSchema: object([]string{"call_id"}, schema{
			"call_id": callIDProp,
			"message": str("What to say next. "+messageRules+" May be omitted to only listen.", "maxLength", 2000),
			"expect":  str("What you want back: text (default), voice or none.", "enum", []string{"none", "text", "voice"}, "default", "text"),
		}),
		Annotations: &mcp.ToolAnnotations{Title: "Next turn", OpenWorldHint: model.Ptr(true), DestructiveHint: model.Ptr(false)},
	}, h.callTurn)

	mcp.AddTool(s, &mcp.Tool{
		Name:  "call_hangup",
		Title: "End a call",
		Description: "End a call, optionally saying `message` first (a short goodbye; it is spoken aloud, so no URLs, " +
			"code, long digit strings or markdown). Safe to call on a call that is already over.",
		InputSchema: object([]string{"call_id"}, schema{
			"call_id": callIDProp,
			"message": str("Optional last words before hanging up. "+messageRules, "maxLength", 2000),
		}),
		Annotations: &mcp.ToolAnnotations{Title: "Hang up", IdempotentHint: true, OpenWorldHint: model.Ptr(true), DestructiveHint: model.Ptr(true)},
	}, h.callHangup)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "call_status",
		Title:       "Call status",
		Description: "Return the full state of a call: status, end_reason, attempts and every turn with its result.",
		InputSchema: object([]string{"call_id"}, schema{"call_id": callIDProp}),
		Annotations: &mcp.ToolAnnotations{Title: "Call status", ReadOnlyHint: true, IdempotentHint: true},
	}, h.callStatus)
	return s
}

type handlers struct{ b Backend }

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func (h handlers) callUser(ctx context.Context, _ *mcp.CallToolRequest, in callUserIn) (*mcp.CallToolResult, CallOutput, error) {
	if strings.TrimSpace(in.Message) == "" {
		return nil, CallOutput{}, errors.New("message is required")
	}
	req := model.CallRequest{
		Say:        &model.Say{Text: in.Message},
		Priority:   in.Priority,
		Device:     in.Device,
		CallerName: in.CallerName,
	}
	if err := client.ApplyExpect(&req, in.Expect, ""); err != nil {
		return nil, CallOutput{}, err
	}
	if in.KeepOpen {
		if req.Mode != model.ModeText && req.Mode != model.ModeVoice {
			return nil, CallOutput{}, errors.New("keep_open=true needs expect text or voice")
		}
		req.Mode = model.ModeConverse
	}
	out, err := h.b.StartCall(ctx, req, true, WaitS)
	if err != nil {
		return nil, CallOutput{}, err
	}
	res := callOutput(out)
	return textResult(summarizeCall(res, in.KeepOpen)), res, nil
}

func (h handlers) callTurn(ctx context.Context, _ *mcp.CallToolRequest, in callTurnIn) (*mcp.CallToolResult, TurnOutput, error) {
	var t model.Turn
	if strings.TrimSpace(in.Message) != "" {
		t.Say = &model.Say{Text: in.Message}
	}
	switch in.Expect {
	case "", "text":
		t.Listen = &model.Listen{Return: []string{"text"}}
	case "voice":
		t.Listen = &model.Listen{Return: []string{"audio"}}
	case "none":
	default:
		return nil, TurnOutput{}, fmt.Errorf("expect must be none, text or voice, not %q", in.Expect)
	}
	if t.Say == nil && t.Listen == nil {
		return nil, TurnOutput{}, errors.New("message is required when expect is none")
	}
	out, err := h.b.Turn(ctx, in.CallID, t, false, WaitS)
	if err != nil {
		return nil, TurnOutput{}, err
	}
	res := TurnOutput{CallID: out.CallID, Turn: out.Turn, Result: out.Result, CallState: out.CallState}
	if res.CallID == "" {
		res.CallID = in.CallID
	}
	return textResult(summarizeTurn(res)), res, nil
}

func (h handlers) callHangup(ctx context.Context, _ *mcp.CallToolRequest, in callHangupIn) (*mcp.CallToolResult, CallOutput, error) {
	var say *model.Say
	if strings.TrimSpace(in.Message) != "" {
		say = &model.Say{Text: in.Message}
	}
	out, err := h.b.Hangup(ctx, in.CallID, say)
	if err != nil {
		return nil, CallOutput{}, err
	}
	res := callOutput(out)
	if res.CallID == "" {
		res.CallID = in.CallID
	}
	msg := fmt.Sprintf("Call %s is %s", res.CallID, res.Status)
	if res.EndReason != nil {
		msg += " (" + *res.EndReason + ")"
	}
	return textResult(msg + "."), res, nil
}

func (h handlers) callStatus(ctx context.Context, _ *mcp.CallToolRequest, in callStatusIn) (*mcp.CallToolResult, StatusOutput, error) {
	c, err := h.b.GetCall(ctx, in.CallID)
	if err != nil {
		return nil, StatusOutput{}, err
	}
	res := StatusOutput{
		CallID: c.CallID, DeviceID: c.DeviceID, DeviceName: c.DeviceName, CallerName: c.CallerName,
		Mode: c.Mode, Priority: c.Priority, Status: c.Status, EndReason: c.EndReason, Attempts: c.Attempts,
		CreatedAt: c.CreatedAt, AnsweredAt: c.AnsweredAt, EndedAt: c.EndedAt, Metadata: c.Metadata,
		Turns: make([]StatusTurn, 0, len(c.Turns)),
	}
	for _, t := range c.Turns {
		st := StatusTurn{Turn: t.Turn, Result: t.Result, StartedAt: t.StartedAt, EndedAt: t.EndedAt}
		if t.Say != nil {
			st.Said = t.Say.Text
		}
		res.Turns = append(res.Turns, st)
	}
	msg := fmt.Sprintf("Call %s: %s", res.CallID, res.Status)
	if res.EndReason != nil {
		msg += " (" + *res.EndReason + ")"
	}
	msg += fmt.Sprintf(", %d attempt(s), %d turn(s).", res.Attempts, len(res.Turns))
	if n := len(res.Turns); n > 0 && res.Turns[n-1].Result != nil {
		msg += " Last answer: " + describeResult(res.Turns[n-1].Result) + "."
	}
	return textResult(msg), res, nil
}

func callOutput(o *model.CallOutcome) CallOutput {
	return CallOutput{CallID: o.CallID, Status: o.Status, CallState: o.CallState, EndReason: o.EndReason,
		Attempts: o.Attempts, Turn: o.Turn, Result: o.Result}
}

// describeResult says in a few words what the user did in a turn.
func describeResult(r *model.TurnResult) string {
	var s string
	switch r.Kind {
	case model.KindSpeech:
		switch {
		case r.Text != nil && *r.Text != "":
			s = fmt.Sprintf("the user said %q", *r.Text)
		case r.AudioURL != nil && *r.AudioURL != "":
			s = "the user answered (recording: " + *r.AudioURL + ")"
		default:
			s = "the user answered"
		}
		if r.Text != nil && r.AudioURL != nil && *r.AudioURL != "" && *r.Text != "" {
			s += " (recording: " + *r.AudioURL + ")"
		}
	case model.KindDTMF:
		d := ""
		if r.DTMF != nil {
			d = *r.DTMF
		}
		s = fmt.Sprintf("the user pressed %q", d)
	case model.KindNoSpeech:
		s = "the user did not say anything"
	case model.KindHangup:
		s = "the user hung up"
	case model.KindNone:
		s = "the message was played"
	default:
		s = "result " + r.Kind
	}
	if r.Error != "" {
		s += " (error: " + r.Error + ")"
	}
	return s
}

func waitingHint() string {
	return " The call is open and waiting for you: reply with call_turn or end it with call_hangup within caller_timeout_s (default 90 s)."
}

func summarizeCall(o CallOutput, keepOpen bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Call %s: ", o.CallID)
	ended := o.Status == model.StatusEnded
	switch {
	case o.Result != nil:
		b.WriteString(describeResult(o.Result) + ".")
	case ended:
		b.WriteString("not answered.")
	default:
		fmt.Fprintf(&b, "still in progress (status %s); check it later with call_status.", o.Status)
	}
	if ended && o.EndReason != nil {
		fmt.Fprintf(&b, " The call has ended (%s", *o.EndReason)
		switch *o.EndReason {
		case model.EndMissed:
			fmt.Fprintf(&b, ": nobody answered after %d attempt(s)", o.Attempts)
		case model.EndDeclined:
			b.WriteString(": the user declined")
		case model.EndPushFailed:
			b.WriteString(": the phone could not be reached")
		}
		b.WriteString(").")
	} else if o.CallState == model.StatusWaitingCaller || o.Status == model.StatusWaitingCaller || keepOpen && !ended && o.Result != nil {
		b.WriteString(waitingHint())
	}
	return b.String()
}

func summarizeTurn(o TurnOutput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Call %s, turn %d: ", o.CallID, o.Turn)
	if o.Result != nil {
		b.WriteString(describeResult(o.Result) + ".")
	} else {
		b.WriteString("no result yet; check it with call_status.")
	}
	switch o.CallState {
	case model.StatusEnded:
		b.WriteString(" The call has ended.")
	case model.StatusWaitingCaller:
		b.WriteString(waitingHint())
	}
	return b.String()
}
