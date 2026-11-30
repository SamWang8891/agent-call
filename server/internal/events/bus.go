// Package events records call events, fans them out to SSE subscribers and
// delivers them to webhooks.
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/auth"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/store"
)

// Stored is an event with its database id (used to dedupe replay and live).
type Stored struct {
	ID    int64
	Event model.Event
}

type Bus struct {
	store  *store.Store
	log    *slog.Logger
	secret []byte
	hc     *http.Client

	mu   sync.Mutex
	subs map[string]map[chan Stored]struct{}
	hook map[string]*webhookQueue

	// RetryDelays for webhook delivery (default 1 s, 5 s, 25 s).
	RetryDelays []time.Duration
}

func NewBus(st *store.Store, log *slog.Logger, secret []byte) *Bus {
	return &Bus{
		store: st, log: log, secret: secret,
		hc:          &http.Client{Timeout: 10 * time.Second},
		subs:        map[string]map[chan Stored]struct{}{},
		hook:        map[string]*webhookQueue{},
		RetryDelays: []time.Duration{time.Second, 5 * time.Second, 25 * time.Second},
	}
}

// SetWebhook registers the webhook URL for a call ("" = none).
func (b *Bus) SetWebhook(callID, url string) {
	if url == "" {
		return
	}
	q := &webhookQueue{url: url, ch: make(chan []byte, 256)}
	b.mu.Lock()
	b.hook[callID] = q
	b.mu.Unlock()
	go b.deliverLoop(callID, q)
}

// Publish persists the event, then sends it to subscribers and the webhook.
func (b *Bus) Publish(ctx context.Context, ev model.Event) {
	if ev.TS.IsZero() {
		ev.TS = time.Now().UTC()
	}
	data, err := json.Marshal(ev)
	if err != nil {
		b.log.Error("event marshal", "err", err)
		return
	}
	rec := &store.Event{CallID: ev.CallID, Type: ev.Event, DataJSON: string(data), TS: ev.TS}
	if err := b.store.InsertEvent(context.WithoutCancel(ctx), rec); err != nil {
		b.log.Error("event insert", "call_id", ev.CallID, "err", err)
	}
	b.log.Info("event", "call_id", ev.CallID, "attempt", ev.Attempt, "event", ev.Event)

	b.mu.Lock()
	for ch := range b.subs[ev.CallID] {
		select {
		case ch <- Stored{ID: rec.ID, Event: ev}:
		default:
			b.log.Warn("event subscriber slow, dropping", "call_id", ev.CallID)
		}
	}
	q := b.hook[ev.CallID]
	if ev.Event == model.EvEnded {
		delete(b.hook, ev.CallID)
	}
	b.mu.Unlock()
	if q != nil {
		select {
		case q.ch <- data:
		default:
			b.log.Warn("webhook queue full, dropping", "call_id", ev.CallID)
		}
		if ev.Event == model.EvEnded {
			close(q.ch)
		}
	}
}

// PublishWithWebhook publishes an event for a call whose webhook queue is
// gone (e.g. call.callback on a call that ended long ago) and delivers it to
// url ("" = none) with the usual retries.
func (b *Bus) PublishWithWebhook(ctx context.Context, ev model.Event, url string) {
	if ev.TS.IsZero() {
		ev.TS = time.Now().UTC()
	}
	b.Publish(ctx, ev)
	if url == "" {
		return
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	q := &webhookQueue{url: url, ch: make(chan []byte, 1)}
	q.ch <- data
	close(q.ch)
	go b.deliverLoop(ev.CallID, q)
}

// Subscribe returns live events for a call. Call Replay after Subscribe and
// skip live events whose ID is <= the last replayed ID.
func (b *Bus) Subscribe(callID string) (<-chan Stored, func()) {
	ch := make(chan Stored, 256)
	b.mu.Lock()
	if b.subs[callID] == nil {
		b.subs[callID] = map[chan Stored]struct{}{}
	}
	b.subs[callID][ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs[callID], ch)
		if len(b.subs[callID]) == 0 {
			delete(b.subs, callID)
		}
		b.mu.Unlock()
	}
}

// Replay returns the stored events of a call after afterID.
func (b *Bus) Replay(ctx context.Context, callID string, afterID int64) ([]Stored, error) {
	rows, err := b.store.ListEvents(ctx, callID, afterID)
	if err != nil {
		return nil, err
	}
	out := make([]Stored, 0, len(rows))
	for _, r := range rows {
		var ev model.Event
		if err := json.Unmarshal([]byte(r.DataJSON), &ev); err != nil {
			continue
		}
		out = append(out, Stored{ID: r.ID, Event: ev})
	}
	return out, nil
}

type webhookQueue struct {
	url string
	ch  chan []byte
}

// deliverLoop posts events in order; each event is tried up to 1+len(RetryDelays) times.
func (b *Bus) deliverLoop(callID string, q *webhookQueue) {
	for body := range q.ch {
		for try := 0; ; try++ {
			err := b.post(q.url, body)
			if err == nil {
				break
			}
			if try >= len(b.RetryDelays) {
				b.log.Warn("webhook gave up", "call_id", callID, "err", err)
				break
			}
			b.log.Warn("webhook failed, retrying", "call_id", callID, "try", try+1, "err", err)
			time.Sleep(b.RetryDelays[try])
		}
	}
}

type statusErr int

func (s statusErr) Error() string { return "webhook HTTP " + http.StatusText(int(s)) }

func (b *Bus) post(url string, body []byte) error {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "agentcall-webhook")
	req.Header.Set("X-AgentCall-Signature", auth.SignWebhook(b.secret, body))
	resp, err := b.hc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return statusErr(resp.StatusCode)
	}
	return nil
}
