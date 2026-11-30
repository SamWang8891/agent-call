// Package e2e runs the whole server with apns.driver=fake against
// fakedevice, which behaves like the iOS app. No iPhone needed; CI runs it.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/app"
	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/call"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

const apiKey = "rk_e2e_test_key"

// fakeAI is an OpenAI-compatible STT + TTS server.
type fakeAI struct {
	srv       *httptest.Server
	mu        sync.Mutex
	sttText   string // returned by /audio/transcriptions
	sttCalls  atomic.Int32
	ttsCalls  atomic.Int32
	ttsInputs []string
	failTTS   atomic.Bool
	sttQueue  []string                                    // answered in order before falling back to sttText
	chat      func(messages []map[string]string) []string // streamed answer pieces
	chatReqs  [][]map[string]string
}

func newFakeAI(t *testing.T) *fakeAI {
	f := &fakeAI{sttText: "好的，延到十点"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/speech":
			f.ttsCalls.Add(1)
			var req struct {
				Input string `json:"input"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			f.ttsInputs = append(f.ttsInputs, req.Input)
			f.mu.Unlock()
			if f.failTTS.Load() {
				http.Error(w, "boom", 500)
				return
			}
			// 40 ms per character, 200..800 ms: short clips keep tests fast.
			ms := min(800, max(200, 40*len([]rune(req.Input))))
			w.Header().Set("Content-Type", "audio/pcm")
			w.Write(audio.Tone(440, ms, audio.PlayRate, 0.3))
		case "/v1/audio/transcriptions":
			f.sttCalls.Add(1)
			_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				io.Copy(io.Discard, p)
			}
			f.mu.Lock()
			text := f.sttText
			if len(f.sttQueue) > 0 {
				text, f.sttQueue = f.sttQueue[0], f.sttQueue[1:]
			}
			f.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]string{"text": text})
		case "/v1/chat/completions":
			var req struct {
				Messages []map[string]string `json:"messages"`
				Stream   bool                `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.mu.Lock()
			f.chatReqs = append(f.chatReqs, req.Messages)
			chat := f.chat
			f.mu.Unlock()
			pieces := []string{"好的。"}
			if chat != nil {
				pieces = chat(req.Messages)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, p := range pieces {
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": p}}}})
				fmt.Fprintf(w, "data: %s\n\n", b)
				w.(http.Flusher).Flush()
				time.Sleep(30 * time.Millisecond)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAI) setSTT(s string) {
	f.mu.Lock()
	f.sttText = s
	f.mu.Unlock()
}

type env struct {
	t        *testing.T
	ai       *fakeAI
	app      *app.App
	srv      *httptest.Server
	deviceID string
	secret   string
	hooks    *hookSink
}

type envOpts struct {
	mutate    func(c *config.Config)
	withAgent bool // add agent "hermes" backed by the fake chat endpoint
}

func newEnv(t *testing.T, o envOpts) *env {
	t.Helper()
	dir := t.TempDir()
	ai := newFakeAI(t)

	cfg := config.Default()
	cfg.ServerSecret = []byte("e2e-secret-e2e-secret-e2e-secret")
	cfg.APNs.Driver = "fake"
	cfg.APIKeys = []config.APIKey{{Name: "e2e", SHA256: sha(apiKey)}}
	cfg.Storage = config.Storage{
		SQLite:        filepath.Join(dir, "agentcall.db"),
		RecordingsDir: filepath.Join(dir, "rec"),
		TTSCacheDir:   filepath.Join(dir, "tts"),
		RetentionDays: 7,
	}
	cfg.STT.Providers = map[string]config.Provider{"local": {BaseURL: ai.srv.URL + "/v1", Model: "whisper"}}
	cfg.TTS.Providers = map[string]config.Provider{"local": {BaseURL: ai.srv.URL + "/v1", Model: "kokoro", Voice: "zf_xiaobei"}}
	cfg.ListenDefaults.SilenceMs = 400
	cfg.Policy.MaxCallsPerHour = 100
	if o.withAgent {
		cfg.Agents = []config.Agent{{ID: "hermes", Name: "Hermes", Kind: "openai_chat", BaseURL: ai.srv.URL + "/v1", ThinkingAfterS: 30}}
	}
	if o.mutate != nil {
		o.mutate(cfg)
	}

	timing := call.DefaultTiming()
	timing.Unit = 50 * time.Millisecond // ring/retry/caller timeouts run 20× faster
	timing.TestCallMinGap = 0

	logLevel := slog.LevelWarn
	if os.Getenv("E2E_DEBUG") != "" {
		logLevel = slog.LevelDebug
	}
	lg := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}))

	// The server needs its own URL in the config (ws_url, audio_url), so start
	// the listener first and plug the handler in afterwards.
	var handler atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.Load().(http.Handler).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg.PublicBaseURL = srv.URL
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(cfg, app.Options{Log: lg, Version: "e2e", Timing: &timing, NoWarmUp: true})
	if err != nil {
		t.Fatal(err)
	}
	handler.Store(a.Handler)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		a.Close(ctx)
	})

	e := &env{t: t, ai: ai, app: a, srv: srv, hooks: newHookSink(t, cfg.ServerSecret)}
	e.pair("sam-iphone")
	return e
}

func sha(s string) string {
	return hashHex(s)
}

// pair creates a pairing code with the API key and redeems it like the app.
func (e *env) pair(name string) {
	var pc model.PairCodeResponse
	e.do("POST", "/v1/devices/pair-codes", apiKey, model.PairCodeRequest{Name: name}, 201, &pc)
	var pr model.PairResponse
	e.do("POST", "/v1/devices/pair", "", model.PairRequest{Code: pc.Code, Name: name, VoIPToken: "abcdef0123456789", APNsEnv: "sandbox", AppVersion: "e2e"}, 201, &pr)
	e.deviceID, e.secret = pr.DeviceID, pr.DeviceSecret
}

// do sends a JSON request and decodes the response; wantStatus 0 = any.
func (e *env) do(method, path, bearer string, body any, wantStatus int, out any) int {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if wantStatus != 0 && resp.StatusCode != wantStatus {
		e.t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, wantStatus, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("decode %s: %v: %s", path, err, raw)
		}
	}
	return resp.StatusCode
}

// call starts a call with wait=true and returns the outcome.
func (e *env) call(req model.CallRequest) model.CallOutcome {
	e.t.Helper()
	var out model.CallOutcome
	e.do("POST", "/v1/calls?wait=true&wait_s=60", apiKey, req, 200, &out)
	return out
}

func (e *env) getCall(id string) model.Call {
	e.t.Helper()
	var c model.Call
	e.do("GET", "/v1/calls/"+id, apiKey, nil, 200, &c)
	return c
}

// waitStatus polls until the call reaches status or the deadline passes.
func (e *env) waitStatus(id, status string, d time.Duration) model.Call {
	e.t.Helper()
	deadline := time.Now().Add(d)
	for {
		c := e.getCall(id)
		if c.Status == status {
			return c
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("call %s: status %s, want %s", id, c.Status, status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ---- audio fixtures ----

// speech is a clip the energy VAD reads as one utterance: a quiet lead-in for
// calibration, ~0.9 s of loud voiced-like tones, then nothing (the device
// streams silence until stop_listening).
func speech() []byte {
	var b []byte
	b = append(b, audio.Noise(400, audio.MicRate, 0.002, 1)...)
	for i, f := range []float64{220, 330, 260} {
		b = append(b, audio.Tone(f, 300, audio.MicRate, 0.3)...)
		_ = i
	}
	return b
}

func amplitude(pcm []byte) float64 {
	s := audio.BytesToInt16(pcm)
	var peak float64
	for _, v := range s {
		peak = math.Max(peak, math.Abs(float64(v)))
	}
	return peak / 32768
}

// ---- webhook sink ----

type hookSink struct {
	srv    *httptest.Server
	mu     sync.Mutex
	events []model.Event
	bad    int
}

func newHookSink(t *testing.T, secret []byte) *hookSink {
	h := &hookSink{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		if !verify(secret, body, r.Header.Get("X-AgentCall-Signature")) {
			h.bad++
			w.WriteHeader(400)
			return
		}
		var ev model.Event
		_ = json.Unmarshal(body, &ev)
		h.events = append(h.events, ev)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hookSink) names() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.events))
	for i, e := range h.events {
		out[i] = e.Event
	}
	return out
}
