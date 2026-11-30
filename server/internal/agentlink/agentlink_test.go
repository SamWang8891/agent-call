package agentlink

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func collect(ch <-chan string) []string {
	var out []string
	for s := range ch {
		out = append(out, s)
	}
	return out
}

func feed(pieces ...string) <-chan string {
	ch := make(chan string, len(pieces))
	for _, p := range pieces {
		ch <- p
	}
	close(ch)
	return ch
}

func TestSentences(t *testing.T) {
	tests := []struct {
		name   string
		pieces []string
		want   []string
	}{
		{"split across pieces", []string{"明天", "會下雨。記", "得帶傘！"}, []string{"明天會下雨。", "記得帶傘！"}},
		{"tail without punctuation", []string{"好的，", "沒問題"}, []string{"好的，沒問題"}},
		{"closing quote stays", []string{"他說「好。」然後走了。"}, []string{"他說「好。」", "然後走了。"}},
		{"english", []string{"Sure. I will", " call at 7."}, []string{"Sure.", "I will call at 7."}},
		{"newline", []string{"第一行\n第二行"}, []string{"第一行", "第二行"}},
		{"marker alone", []string{"晚安。", "[[hangup]]"}, []string{"晚安。", "[[hangup]]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := collect(Sentences(context.Background(), feed(tt.pieces...))); !slices.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOpenAIChatStream(t *testing.T) {
	var got struct {
		Model    string    `json:"model"`
		Messages []Message `json:"messages"`
		Stream   bool      `json:"stream"`
	}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, p := range []string{"你", "好。"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", p)
		}
		fmt.Fprint(w, ": comment\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	a := &OpenAIChat{BaseURL: srv.URL + "/v1/", APIKey: "k", Model: "hermes-agent", SystemPrompt: "sys"}
	out, errc := a.Reply(context.Background(), Request{History: []Message{{Role: "user", Content: "a"}, {Role: "assistant", Content: "b"}}, Text: "c"})
	if s := strings.Join(collect(out), ""); s != "你好。" {
		t.Fatalf("answer %q", s)
	}
	select {
	case err := <-errc:
		t.Fatal(err)
	default:
	}
	if auth != "Bearer k" || !got.Stream || got.Model != "hermes-agent" || len(got.Messages) != 4 || got.Messages[0].Role != "system" || got.Messages[3].Content != "c" {
		t.Fatalf("request: auth %q %+v", auth, got)
	}
}

func TestOpenAIChatErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string // "" = plain JSON answer "hi"
	}{
		{"http error", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "bad key", 401) }, "agent HTTP 401"},
		{"error event", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"error\":{\"message\":\"overloaded\"}}\n\n")
		}, "overloaded"},
		{"non-streaming answer", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			out, errc := (&OpenAIChat{BaseURL: srv.URL}).Reply(context.Background(), Request{Text: "x"})
			text := strings.Join(collect(out), "")
			var err error
			select {
			case err = <-errc:
			default:
			}
			if tt.want == "" {
				if err != nil || text != "hi" {
					t.Fatalf("text %q err %v", text, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err %v, want %q", err, tt.want)
			}
		})
	}
}

func TestWebhook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if req["text"] != "幾點了" {
			http.Error(w, "bad", 400)
			return
		}
		io.WriteString(w, `{"say":"七點了。","hangup":true}`)
	}))
	defer srv.Close()
	out, _ := (&Webhook{URL: srv.URL}).Reply(context.Background(), Request{Text: "幾點了"})
	if s := strings.Join(collect(out), ""); s != "七點了。"+HangupMarker {
		t.Fatalf("answer %q", s)
	}
}
