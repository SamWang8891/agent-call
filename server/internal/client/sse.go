package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

// Events follows the SSE stream of one call. Recorded events are replayed
// first, then live ones follow. The event channel closes after call.ended,
// at EOF, on an error or when ctx ends; the error channel then yields the
// reason (nothing after call.ended, ErrStreamClosed for EOF before
// call.ended, ctx.Err() on cancel) and closes.
//
// Events returns once the response headers arrived (or the request failed),
// so a caller knows the stream is open when it gets the channels.
func (c *Client) Events(ctx context.Context, callID string) (<-chan model.Event, <-chan error) {
	evc := make(chan model.Event, 16)
	errc := make(chan error, 1)
	resp, err := c.openStream(ctx, "/v1/calls/"+url.PathEscape(callID)+"/events")
	if err != nil {
		errc <- err
		close(evc)
		close(errc)
		return evc, errc
	}
	go func() {
		defer resp.Body.Close()
		ended := false
		err := readSSE(resp.Body, func(name, data string) error {
			var ev model.Event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				return fmt.Errorf("agentcall: bad %q event: %w", name, err)
			}
			if ev.Event == "" {
				ev.Event = name
			}
			select {
			case evc <- ev:
			case <-ctx.Done():
				return ctx.Err()
			}
			if ev.Event == model.EvEnded {
				ended = true
				return errStop
			}
			return nil
		})
		finishStream(ctx, evc, errc, err, ended)
	}()
	return evc, errc
}

// FakePush follows the fake push stream of a device ("" = the NewDevice id;
// only when the server runs apns.driver = fake). Each `event: push` carries
// the full APNs body; its agentcall object is sent on the payload channel. The
// stream has no natural end: the error channel yields ctx.Err() on cancel,
// ErrStreamClosed at EOF or the failure, then both channels close.
//
// FakePush returns once the response headers arrived (or the request
// failed), so the device is subscribed when the caller gets the channels.
func (c *Client) FakePush(ctx context.Context, deviceID string) (<-chan push.Payload, <-chan error) {
	pc := make(chan push.Payload, 16)
	errc := make(chan error, 1)
	resp, err := c.openStream(ctx, c.devicePath(deviceID, "/fake-push"))
	if err != nil {
		errc <- err
		close(pc)
		close(errc)
		return pc, errc
	}
	go func() {
		defer resp.Body.Close()
		err := readSSE(resp.Body, func(name, data string) error {
			if name != "push" {
				return nil
			}
			var body struct {
				AgentCall *push.Payload `json:"agentcall"`
			}
			if err := json.Unmarshal([]byte(data), &body); err != nil {
				return fmt.Errorf("agentcall: bad push event: %w", err)
			}
			if body.AgentCall == nil {
				return errors.New("agentcall: push event without a agentcall object")
			}
			select {
			case pc <- *body.AgentCall:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		finishStream(ctx, pc, errc, err, false)
	}()
	return pc, errc
}

func (c *Client) openStream(ctx context.Context, p string) (*http.Response, error) {
	resp, err := c.send(ctx, http.MethodGet, p, nil, nil, true, "text/event-stream")
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// errStop ends readSSE without an error.
var errStop = errors.New("stop")

// finishStream reports why a stream ended and closes both channels.
func finishStream[T any](ctx context.Context, out chan T, errc chan error, err error, ended bool) {
	switch {
	case errors.Is(err, errStop) || ended:
		err = nil
	case ctx.Err() != nil:
		err = ctx.Err()
	case err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		err = ErrStreamClosed
	}
	if err != nil {
		errc <- err
	}
	close(out)
	close(errc)
}

// readSSE parses a text/event-stream and calls fn for every dispatched event
// (name defaults to "message"; multi-line data is joined with "\n"). Comment
// lines and the id/retry fields are ignored. It returns fn's first error, the
// read error, or io.EOF at the end of the stream; an unterminated event at
// EOF is dropped, as the SSE spec says.
func readSSE(r io.Reader, fn func(name, data string) error) error {
	br := bufio.NewReader(r)
	var (
		name    string
		data    strings.Builder
		hasData bool
	)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return err
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if hasData {
				n := name
				if n == "" {
					n = "message"
				}
				if err := fn(n, data.String()); err != nil {
					return err
				}
			}
			name, hasData = "", false
			data.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			if hasData {
				data.WriteByte('\n')
			}
			data.WriteString(value)
			hasData = true
		}
	}
}
