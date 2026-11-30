// Package push defines how the server wakes a phone. The APNs driver lives in
// internal/apns; this package has the payload, the interface and the log and
// fake drivers. A later FCM driver for Android would implement Pusher too.
package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// MaxPayloadBytes is the APNs VoIP payload limit.
const MaxPayloadBytes = 5120

// Payload is the "agentcall" object of the push (api/push-payload.md).
type Payload struct {
	V            int    `json:"v"`
	Type         string `json:"type"` // call | cancel
	CallID       string `json:"call_id"`
	Attempt      int    `json:"attempt,omitempty"`
	CallerName   string `json:"caller_name,omitempty"`
	Handle       string `json:"handle,omitempty"`
	HandleType   string `json:"handle_type,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Priority     string `json:"priority,omitempty"`
	RingTimeoutS int    `json:"ring_timeout_s,omitempty"`
	AlarmAt      int64  `json:"alarm_at,omitempty"`
	Preview      string `json:"preview,omitempty"` // start of the message, for the missed-call notification
	WSURL        string `json:"ws_url,omitempty"`
	CallToken    string `json:"call_token,omitempty"`
}

// Body returns the full APNs JSON body and checks the size limit.
func (p Payload) Body() ([]byte, error) {
	b, err := json.Marshal(struct {
		APS       struct{} `json:"aps"`
		AgentCall Payload  `json:"agentcall"`
	}{AgentCall: p})
	if err != nil {
		return nil, err
	}
	if len(b) > MaxPayloadBytes {
		return nil, fmt.Errorf("push payload is %d bytes, limit %d", len(b), MaxPayloadBytes)
	}
	return b, nil
}

// Target is where a push goes.
type Target struct {
	DeviceID string
	Platform string // ios
	Token    string // hex
	Env      string // sandbox | production
}

// Pusher sends one push. Errors wrapping ErrBadToken mean the device token is
// dead (wrong environment, app removed) and retrying will not help.
type Pusher interface {
	Push(ctx context.Context, t Target, p Payload) error
}

var ErrBadToken = errors.New("push token rejected")

// Log only logs pushes. Useful before the APNs key exists.
type Log struct{ Logger *slog.Logger }

func (l Log) Push(ctx context.Context, t Target, p Payload) error {
	body, err := p.Body()
	if err != nil {
		return err
	}
	lg := l.Logger
	if lg == nil {
		lg = slog.Default()
	}
	lg.Info("push (log driver, not sent)", "device_id", t.DeviceID, "call_id", p.CallID, "attempt", p.Attempt, "type", p.Type, "bytes", len(body))
	return nil
}

// Fake hands pushes to subscribers (agentcall fake-device over SSE) instead of
// APNs. A push with no subscriber is dropped, like a phone that is offline.
type Fake struct {
	mu   sync.Mutex
	subs map[string]map[chan []byte]struct{}
}

func NewFake() *Fake { return &Fake{subs: map[string]map[chan []byte]struct{}{}} }

func (f *Fake) Push(ctx context.Context, t Target, p Payload) error {
	body, err := p.Body()
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for ch := range f.subs[t.DeviceID] {
		select {
		case ch <- body:
		default:
		}
	}
	return nil
}

// Subscribe returns a channel of push bodies for a device and a cancel func.
func (f *Fake) Subscribe(deviceID string) (<-chan []byte, func()) {
	ch := make(chan []byte, 16)
	f.mu.Lock()
	if f.subs[deviceID] == nil {
		f.subs[deviceID] = map[chan []byte]struct{}{}
	}
	f.subs[deviceID][ch] = struct{}{}
	f.mu.Unlock()
	return ch, func() {
		f.mu.Lock()
		delete(f.subs[deviceID], ch)
		f.mu.Unlock()
	}
}

// Subscribers reports how many fake devices listen for deviceID.
func (f *Fake) Subscribers(deviceID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs[deviceID])
}
