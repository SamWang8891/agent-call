package call

import (
	"context"
	"encoding/json"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/model"
)

// GetCall reads a call with all of its turns.
func (e *Engine) GetCall(ctx context.Context, callID string) (*model.Call, error) {
	c, err := e.d.Store.GetCall(ctx, callID)
	if err != nil {
		return nil, apiErr(404, "not_found", "call %s not found", callID)
	}
	out := &model.Call{
		CallID: c.ID, DeviceID: c.DeviceID, APIKeyName: c.APIKeyName, CallerName: c.CallerName,
		Mode: c.Mode, Priority: c.Priority, Status: c.Status, Attempts: c.Attempt,
		CreatedAt: c.CreatedAt, AnsweredAt: c.AnsweredAt, EndedAt: c.EndedAt, Turns: []model.TurnRecord{},
	}
	if c.EndReason != "" {
		out.EndReason = model.Ptr(c.EndReason)
	}
	if c.MetadataJSON != "" {
		_ = json.Unmarshal([]byte(c.MetadataJSON), &out.Metadata)
	}
	out.CalledBackAt = c.CallbackAt
	if c.CallbackResultJSON != "" {
		out.CallbackResult = &model.TurnResult{}
		_ = json.Unmarshal([]byte(c.CallbackResultJSON), out.CallbackResult)
	}
	if d, err := e.d.Store.GetDevice(ctx, c.DeviceID); err == nil {
		out.DeviceName = d.Name
	}
	turns, err := e.d.Store.ListTurns(ctx, callID)
	if err != nil {
		return nil, apiErr(500, "internal", "%v", err)
	}
	for _, t := range turns {
		tr := model.TurnRecord{Turn: t.Idx, StartedAt: t.StartedAt, EndedAt: t.EndedAt}
		if t.SayJSON != "" {
			tr.Say = &model.Say{}
			_ = json.Unmarshal([]byte(t.SayJSON), tr.Say)
		}
		if t.ListenJSON != "" {
			tr.Listen = &model.Listen{}
			_ = json.Unmarshal([]byte(t.ListenJSON), tr.Listen)
		}
		if t.ResultJSON != "" {
			tr.Result = &model.TurnResult{}
			_ = json.Unmarshal([]byte(t.ResultJSON), tr.Result)
		}
		out.Turns = append(out.Turns, tr)
	}
	return out, nil
}

// Outcome summarizes a call: its status and the latest finished turn.
func (e *Engine) Outcome(ctx context.Context, callID string) (*model.CallOutcome, error) {
	c, err := e.GetCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	out := &model.CallOutcome{
		TurnOutcome: model.TurnOutcome{CallID: c.CallID, CallState: c.Status},
		Status:      c.Status, EndReason: c.EndReason, Attempts: c.Attempts, Metadata: c.Metadata,
	}
	for i := len(c.Turns) - 1; i >= 0; i-- {
		if c.Turns[i].Result != nil {
			out.Turn = c.Turns[i].Turn
			out.Result = c.Turns[i].Result
			break
		}
	}
	return out, nil
}

// TurnOutcome returns the outcome of one turn (result may still be nil).
func (e *Engine) TurnOutcome(ctx context.Context, callID string, turn int) (*model.TurnOutcome, error) {
	c, err := e.GetCall(ctx, callID)
	if err != nil {
		return nil, err
	}
	out := &model.TurnOutcome{CallID: callID, Turn: turn, CallState: c.Status}
	for _, t := range c.Turns {
		if t.Turn == turn {
			out.Result = t.Result
		}
	}
	return out, nil
}

// WaitFirst blocks until the call ends or, for converse calls, until the
// first turn has a result. ok=false means maxWait passed first.
func (e *Engine) WaitFirst(ctx context.Context, callID string, maxWait time.Duration) (*model.CallOutcome, bool, error) {
	c, err := e.d.Store.GetCall(ctx, callID)
	if err != nil {
		return nil, false, apiErr(404, "not_found", "call %s not found", callID)
	}
	converse := c.Mode == model.ModeConverse
	done := func(ev model.Event) bool {
		if ev.Event == model.EvEnded {
			return true
		}
		return converse && ev.Event == model.EvResult && intField(ev.Fields, "turn") >= 1
	}
	ok, err := e.waitFor(ctx, callID, maxWait, done)
	if err != nil {
		return nil, false, err
	}
	o, err := e.Outcome(ctx, callID)
	return o, ok, err
}

// WaitTurn blocks until turn has a result or the call ends.
func (e *Engine) WaitTurn(ctx context.Context, callID string, turn int, maxWait time.Duration) (*model.TurnOutcome, bool, error) {
	done := func(ev model.Event) bool {
		return ev.Event == model.EvEnded || (ev.Event == model.EvResult && intField(ev.Fields, "turn") == turn)
	}
	ok, err := e.waitFor(ctx, callID, maxWait, done)
	if err != nil {
		return nil, false, err
	}
	o, err := e.TurnOutcome(ctx, callID, turn)
	return o, ok, err
}

// WaitEnded blocks until the call has ended.
func (e *Engine) WaitEnded(ctx context.Context, callID string, maxWait time.Duration) (bool, error) {
	return e.waitFor(ctx, callID, maxWait, func(ev model.Event) bool { return ev.Event == model.EvEnded })
}

func (e *Engine) waitFor(ctx context.Context, callID string, maxWait time.Duration, done func(model.Event) bool) (bool, error) {
	live, cancel := e.d.Bus.Subscribe(callID)
	defer cancel()
	past, err := e.d.Bus.Replay(ctx, callID, 0)
	if err != nil {
		return false, apiErr(500, "internal", "%v", err)
	}
	var last int64
	for _, s := range past {
		last = s.ID
		if done(s.Event) {
			return true, nil
		}
	}
	// Events may have been purged by retention; the call row is the truth.
	if c, err := e.d.Store.GetCall(ctx, callID); err == nil && c.Status == model.StatusEnded {
		return true, nil
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	for {
		select {
		case s := <-live:
			if s.ID <= last {
				continue
			}
			if done(s.Event) {
				return true, nil
			}
		case <-timer.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func intField(m map[string]any, k string) int {
	switch v := m[k].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case int64:
		return int(v)
	}
	return 0
}
