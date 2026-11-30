// Package agentlink talks to the agents a user can call (Hermes and others):
// it sends what the user said and streams the agent's answer back.
//
// Two kinds of agent:
//   - openai_chat: any OpenAI-compatible POST {base_url}/chat/completions with
//     stream=true (the Hermes API server, Open WebUI pipes, plain LLMs).
//   - webhook: POST {url} with the transcript; the answer is JSON {say, hangup}.
package agentlink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Message is one chat message of the call's history.
type Message struct {
	Role    string `json:"role"` // system | user | assistant
	Content string `json:"content"`
}

// Request is one exchange: the history so far plus what the user just said.
type Request struct {
	CallID  string
	Turn    int
	History []Message // without the system prompt
	Text    string    // the user's words (STT)
}

// Agent answers a Request. Reply returns a channel of text pieces (in order)
// and closes it when the answer is complete; a non-nil error is sent on errc
// before the channel closes.
type Agent interface {
	Reply(ctx context.Context, req Request) (<-chan string, <-chan error)
}

// HangupMarker in an answer asks Agent Call to end the call after speaking.
const HangupMarker = "[[hangup]]"

// OpenAIChat is an OpenAI-compatible chat completions endpoint.
type OpenAIChat struct {
	BaseURL      string
	APIKey       string
	Model        string
	SystemPrompt string
	HC           *http.Client // nil = no client timeout (ctx bounds it)
}

func (a *OpenAIChat) Reply(ctx context.Context, req Request) (<-chan string, <-chan error) {
	out := make(chan string, 64)
	errc := make(chan error, 1)
	go func() {
		defer close(out)
		msgs := make([]Message, 0, len(req.History)+2)
		if a.SystemPrompt != "" {
			msgs = append(msgs, Message{Role: "system", Content: a.SystemPrompt})
		}
		msgs = append(msgs, req.History...)
		msgs = append(msgs, Message{Role: "user", Content: req.Text})
		body, _ := json.Marshal(map[string]any{"model": a.Model, "messages": msgs, "stream": true})
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			errc <- err
			return
		}
		hreq.Header.Set("Content-Type", "application/json")
		hreq.Header.Set("Accept", "text/event-stream")
		if a.APIKey != "" {
			hreq.Header.Set("Authorization", "Bearer "+a.APIKey)
		}
		hc := a.HC
		if hc == nil {
			hc = &http.Client{}
		}
		resp, err := hc.Do(hreq)
		if err != nil {
			errc <- fmt.Errorf("agent request: %w", err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			errc <- fmt.Errorf("agent HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
			return
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			// The endpoint ignored stream=true: one JSON answer.
			var r struct {
				Choices []struct {
					Message Message `json:"message"`
				} `json:"choices"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
				errc <- fmt.Errorf("agent answer: %w", err)
				return
			}
			if len(r.Choices) > 0 {
				send(ctx, out, r.Choices[0].Message.Content)
			}
			return
		}
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			data, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				return
			}
			var ev struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				continue
			}
			if ev.Error != nil {
				errc <- errors.New("agent: " + ev.Error.Message)
				return
			}
			for _, c := range ev.Choices {
				if c.Delta.Content != "" && !send(ctx, out, c.Delta.Content) {
					return
				}
			}
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil {
			errc <- fmt.Errorf("agent stream: %w", err)
		}
	}()
	return out, errc
}

func send(ctx context.Context, out chan<- string, s string) bool {
	select {
	case out <- s:
		return true
	case <-ctx.Done():
		return false
	}
}

// Webhook posts the exchange as JSON and expects {"say": "...", "hangup": bool}.
type Webhook struct {
	URL    string
	APIKey string
	HC     *http.Client
}

func (w *Webhook) Reply(ctx context.Context, req Request) (<-chan string, <-chan error) {
	out := make(chan string, 1)
	errc := make(chan error, 1)
	go func() {
		defer close(out)
		body, _ := json.Marshal(map[string]any{"call_id": req.CallID, "turn": req.Turn, "text": req.Text, "history": req.History})
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
		if err != nil {
			errc <- err
			return
		}
		hreq.Header.Set("Content-Type", "application/json")
		if w.APIKey != "" {
			hreq.Header.Set("Authorization", "Bearer "+w.APIKey)
		}
		hc := w.HC
		if hc == nil {
			hc = &http.Client{Timeout: 5 * time.Minute}
		}
		resp, err := hc.Do(hreq)
		if err != nil {
			errc <- fmt.Errorf("agent webhook: %w", err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			errc <- fmt.Errorf("agent webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
			return
		}
		var r struct {
			Say    string `json:"say"`
			Hangup bool   `json:"hangup"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			errc <- fmt.Errorf("agent webhook answer: %w", err)
			return
		}
		text := r.Say
		if r.Hangup {
			text += HangupMarker
		}
		send(ctx, out, text)
	}()
	return out, errc
}

// Sentences regroups streamed text pieces into whole sentences, so speech
// can start after the first one. It splits after 。！？!?； and newlines
// (and after "." followed by a space), and flushes the rest at the end.
func Sentences(ctx context.Context, pieces <-chan string) <-chan string {
	out := make(chan string, 16)
	go func() {
		defer close(out)
		var buf []rune
		flush := func(all bool) bool {
			for {
				cut := -1
				for i, r := range buf {
					switch r {
					case '。', '！', '？', '!', '?', '；', '\n':
						cut = i
					case '.':
						if i+1 < len(buf) && buf[i+1] == ' ' {
							cut = i
						}
					}
					if cut >= 0 {
						// Keep closing quotes/brackets with the sentence.
						for cut+1 < len(buf) && strings.ContainsRune("」』）)\"'", buf[cut+1]) {
							cut++
						}
						break
					}
				}
				if cut < 0 {
					break
				}
				s := strings.TrimSpace(string(buf[:cut+1]))
				buf = buf[cut+1:]
				if s != "" && !send(ctx, out, s) {
					return false
				}
			}
			if all {
				if s := strings.TrimSpace(string(buf)); s != "" {
					buf = nil
					return send(ctx, out, s)
				}
			}
			return true
		}
		for p := range pieces {
			buf = append(buf, []rune(p)...)
			if !flush(false) {
				return
			}
		}
		flush(true)
	}()
	return out
}
