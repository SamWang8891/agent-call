package tts

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SamWang8891/agent-call/server/internal/audio"
)

type speechReq struct {
	Path           string
	Auth           string
	ContentType    string
	Model          string `json:"model"`
	Voice          string `json:"voice"`
	Input          string `json:"input"`
	ResponseFormat string `json:"response_format"`
}

type reply struct {
	status      int
	contentType string
	body        []byte
}

// fake is an OpenAI-style /audio/speech server whose answer depends on the
// requested response_format.
type fake struct {
	mu   sync.Mutex
	reqs []speechReq
	srv  *httptest.Server
}

func newFake(t *testing.T, answer func(r speechReq) reply) *fake {
	t.Helper()
	f := &fake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sr speechReq
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &sr)
		sr.Path, sr.Auth, sr.ContentType = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		f.mu.Lock()
		f.reqs = append(f.reqs, sr)
		f.mu.Unlock()
		rep := answer(sr)
		if rep.contentType != "" {
			w.Header().Set("Content-Type", rep.contentType)
		}
		w.WriteHeader(rep.status)
		_, _ = w.Write(rep.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) requests() []speechReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]speechReq(nil), f.reqs...)
}

func (f *fake) formats() []string {
	var out []string
	for _, r := range f.requests() {
		out = append(out, r.ResponseFormat)
	}
	return out
}

func (f *fake) client(key string) *Client {
	return New(Provider{Name: "local", BaseURL: f.srv.URL + "/v1/", Model: "kokoro", Voice: "zf_xiaobei", APIKey: key}, nil)
}

// auFile wraps s16le mono PCM in a Sun .au container, a non-RIFF format
// ffmpeg reads without extra codecs.
func auFile(pcm []byte, rate int) []byte {
	var b bytes.Buffer
	b.WriteString(".snd")
	for _, v := range []uint32{24, uint32(len(pcm)), 3, uint32(rate), 1} {
		_ = binary.Write(&b, binary.BigEndian, v)
	}
	for _, s := range audio.BytesToInt16(pcm) {
		_ = binary.Write(&b, binary.BigEndian, s)
	}
	return b.Bytes()
}

func needFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}
}

func TestSynthesizeRequest(t *testing.T) {
	pcm := audio.Tone(300, 200, audio.PlayRate, 0.5)
	tests := []struct {
		name      string
		key       string
		voice     string
		wantVoice string
		wantAuth  string
	}{
		{"default voice with auth", "sk-1", "", "zf_xiaobei", "Bearer sk-1"},
		{"voice override without auth", "", "zh-TW-HsiaoChenNeural", "zh-TW-HsiaoChenNeural", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, func(speechReq) reply {
				return reply{status: 200, contentType: "audio/pcm", body: append(append([]byte(nil), pcm...), 0x7f)}
			})
			got, err := f.client(tt.key).Synthesize(context.Background(), "你好。", tt.voice)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, pcm) {
				t.Errorf("pcm: got %d bytes, want %d (odd byte dropped)", len(got), len(pcm))
			}
			reqs := f.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests", len(reqs))
			}
			r := reqs[0]
			want := speechReq{Path: "/v1/audio/speech", Auth: tt.wantAuth, ContentType: "application/json",
				Model: "kokoro", Voice: tt.wantVoice, Input: "你好。", ResponseFormat: "pcm"}
			if r != want {
				t.Errorf("request = %+v, want %+v", r, want)
			}
		})
	}
}

func TestSynthesizeWAVFallback(t *testing.T) {
	pcm := audio.Tone(300, 200, audio.PlayRate, 0.5)
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newFake(t, func(r speechReq) reply {
				if r.ResponseFormat == "pcm" {
					return reply{status: status, body: []byte(`{"detail":"response_format pcm not supported"}`)}
				}
				return reply{status: 200, contentType: "audio/wav", body: audio.EncodeWAV(pcm, audio.PlayRate)}
			})
			c := f.client("")
			for i := range 2 {
				got, err := c.Synthesize(context.Background(), "第一句。", "")
				if err != nil {
					t.Fatalf("call %d: %v", i, err)
				}
				if !bytes.Equal(got, pcm) {
					t.Fatalf("call %d: got %d bytes, want %d", i, len(got), len(pcm))
				}
			}
			if got, want := strings.Join(f.formats(), ","), "pcm,wav,wav"; got != want {
				t.Fatalf("formats asked = %s, want %s", got, want)
			}
		})
	}
}

func TestSynthesizeFallbackFailsToo(t *testing.T) {
	f := newFake(t, func(r speechReq) reply {
		return reply{status: 400, body: []byte("unknown voice " + r.ResponseFormat)}
	})
	c := f.client("")
	for range 2 {
		_, err := c.Synthesize(context.Background(), "你好", "nobody")
		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != 400 || !strings.Contains(err.Error(), "unknown voice wav") {
			t.Fatalf("err = %v", err)
		}
	}
	// The wav switch is only remembered after wav worked.
	if got, want := strings.Join(f.formats(), ","), "pcm,wav,pcm,wav"; got != want {
		t.Fatalf("formats asked = %s, want %s", got, want)
	}
}

func TestSynthesizeDecoding(t *testing.T) {
	tone16k := audio.Tone(300, 1000, audio.MicRate, 0.5)
	tone24k := audio.Tone(300, 1000, audio.PlayRate, 0.5)
	tests := []struct {
		name      string
		ffmpeg    bool
		rejectPCM bool
		reply     reply
		wantLen   int // bytes
		wantErr   string
	}{
		{
			name:    "wav at 16 kHz is resampled to 24 kHz",
			reply:   reply{status: 200, contentType: "audio/wav", body: audio.EncodeWAV(tone16k, audio.MicRate)},
			wantLen: len(tone24k),
		},
		{
			name:      "wav fallback at 22050 Hz is resampled",
			rejectPCM: true,
			reply:     reply{status: 200, contentType: "audio/wav", body: audio.EncodeWAV(audio.Tone(300, 1000, 22050, 0.5), 22050)},
			wantLen:   len(tone24k),
		},
		{
			name:      "non-wav body after asking for wav goes through ffmpeg",
			ffmpeg:    true,
			rejectPCM: true,
			reply:     reply{status: 200, contentType: "audio/mpeg", body: auFile(tone16k, audio.MicRate)},
			wantLen:   len(tone24k),
		},
		{
			name:    "compressed content type after asking for pcm goes through ffmpeg",
			ffmpeg:  true,
			reply:   reply{status: 200, contentType: "audio/mpeg", body: auFile(tone16k, audio.MicRate)},
			wantLen: len(tone24k),
		},
		{
			name:    "json body with 200 is an error",
			reply:   reply{status: 200, contentType: "application/json", body: []byte(`{"error":"model loading"}`)},
			wantErr: "model loading",
		},
		{
			name:    "error body surfaced",
			reply:   reply{status: 503, contentType: "text/plain", body: []byte("kokoro is warming up")},
			wantErr: "HTTP 503: kokoro is warming up",
		},
		{
			name:    "empty body",
			reply:   reply{status: 200, contentType: "audio/pcm"},
			wantLen: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.ffmpeg {
				needFFmpeg(t)
			}
			f := newFake(t, func(r speechReq) reply {
				if tt.rejectPCM && r.ResponseFormat == "pcm" {
					return reply{status: 400, body: []byte("no pcm")}
				}
				return tt.reply
			})
			got, err := f.client("").Synthesize(context.Background(), "測試。", "")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if diff := len(got) - tt.wantLen; diff < -200 || diff > 200 || len(got)%2 != 0 {
				t.Fatalf("got %d bytes, want about %d", len(got), tt.wantLen)
			}
			if tt.wantLen > 0 {
				if lvl := audio.RMSdBFS(audio.BytesToInt16(got)); lvl < -10 || lvl > -8.5 {
					t.Fatalf("level %.2f dBFS, want about -9", lvl)
				}
			}
		})
	}
}

func TestSynthesizeErrorBodyTruncated(t *testing.T) {
	body := strings.Repeat("x", 300) + "TAIL"
	f := newFake(t, func(speechReq) reply { return reply{status: 500, body: []byte(body)} })
	_, err := f.client("").Synthesize(context.Background(), "hi", "")
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), strings.Repeat("x", 300)) || strings.Contains(err.Error(), "TAIL") {
		t.Fatalf("err = %v", err)
	}
}

func TestSynthesizeBlankText(t *testing.T) {
	f := newFake(t, func(speechReq) reply { return reply{status: 500} })
	got, err := f.client("").Synthesize(context.Background(), "  \n", "")
	if err != nil || len(got) != 0 || len(f.requests()) != 0 {
		t.Fatalf("got %d bytes, err %v, %d requests", len(got), err, len(f.requests()))
	}
}

func TestSynthesizeConcurrentFallback(t *testing.T) {
	pcm := audio.Tone(300, 100, audio.PlayRate, 0.5)
	f := newFake(t, func(r speechReq) reply {
		if r.ResponseFormat == "pcm" {
			return reply{status: 422}
		}
		return reply{status: 200, body: audio.EncodeWAV(pcm, audio.PlayRate)}
	})
	c := f.client("")
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c.Synthesize(context.Background(), "你好", "")
			if err != nil || !bytes.Equal(got, pcm) {
				t.Errorf("got %d bytes, err %v", len(got), err)
			}
		}()
	}
	wg.Wait()
	if !c.useWAV.Load() {
		t.Fatal("wav switch not remembered")
	}
}

func TestCache(t *testing.T) {
	pcm := audio.Tone(300, 200, audio.PlayRate, 0.5)
	f := newFake(t, func(speechReq) reply { return reply{status: 200, body: pcm} })
	dir := t.TempDir()
	c := NewCache(f.client(""), dir)
	ctx := context.Background()

	for i := range 2 {
		got, err := c.Synthesize(ctx, "我晚點再打給你。", "")
		if err != nil || !bytes.Equal(got, pcm) {
			t.Fatalf("call %d: %d bytes, err %v", i, len(got), err)
		}
	}
	if n := len(f.requests()); n != 1 {
		t.Fatalf("inner called %d times for two identical requests, want 1", n)
	}

	// voice "" and the provider's own voice share an entry.
	if _, err := c.Synthesize(ctx, "我晚點再打給你。", "zf_xiaobei"); err != nil || len(f.requests()) != 1 {
		t.Fatalf("explicit default voice missed the cache: %d requests, err %v", len(f.requests()), err)
	}
	// Another voice or text is a different entry.
	_, _ = c.Synthesize(ctx, "我晚點再打給你。", "other")
	_, _ = c.Synthesize(ctx, "再見。", "")
	if n := len(f.requests()); n != 3 {
		t.Fatalf("inner called %d times, want 3", n)
	}

	path := c.path("我晚點再打給你。", "zf_xiaobei")
	rel, _ := filepath.Rel(dir, path)
	base := filepath.Base(path)
	if filepath.Dir(rel) != base[:2] || len(base) != 64+len(".pcm") || filepath.Ext(base) != ".pcm" {
		t.Fatalf("cache path = %s", rel)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, pcm) {
		t.Fatalf("cache file: %d bytes, err %v", len(data), err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "*", "*.tmp"))
	if len(leftovers) != 0 {
		t.Fatalf("temp files left: %v", leftovers)
	}
}

func TestCacheReadErrorFallsThrough(t *testing.T) {
	pcm := audio.Tone(300, 100, audio.PlayRate, 0.5)
	f := newFake(t, func(speechReq) reply { return reply{status: 200, body: pcm} })
	c := NewCache(f.client(""), t.TempDir())
	// A directory where the cache file should be: reads and writes both fail.
	if err := os.MkdirAll(c.path("你好", "zf_xiaobei"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		got, err := c.Synthesize(context.Background(), "你好", "")
		if err != nil || !bytes.Equal(got, pcm) {
			t.Fatalf("call %d: %d bytes, err %v", i, len(got), err)
		}
	}
	if n := len(f.requests()); n != 2 {
		t.Fatalf("inner called %d times, want 2", n)
	}
}

func TestCacheDoesNotStoreErrors(t *testing.T) {
	fail := true
	var mu sync.Mutex
	pcm := audio.Tone(300, 100, audio.PlayRate, 0.5)
	f := newFake(t, func(speechReq) reply {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return reply{status: 500, body: []byte("down")}
		}
		return reply{status: 200, body: pcm}
	})
	c := NewCache(f.client(""), t.TempDir())
	if _, err := c.Synthesize(context.Background(), "你好", ""); err == nil {
		t.Fatal("want error")
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	got, err := c.Synthesize(context.Background(), "你好", "")
	if err != nil || !bytes.Equal(got, pcm) {
		t.Fatalf("after recovery: %d bytes, err %v", len(got), err)
	}
}

func TestCacheDisabled(t *testing.T) {
	pcm := audio.Tone(300, 100, audio.PlayRate, 0.5)
	f := newFake(t, func(speechReq) reply { return reply{status: 200, body: pcm} })
	c := NewCache(f.client(""), "")
	for range 2 {
		if _, err := c.Synthesize(context.Background(), "你好", ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.requests()); n != 2 || c.Name() != "local" {
		t.Fatalf("inner called %d times, name %q", n, c.Name())
	}
}
