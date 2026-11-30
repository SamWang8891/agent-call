package stt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/audio"
)

// seen is what the fake server recorded about one request.
type seen struct {
	method, path, auth, contentType string
	fields                          map[string][]string
	fileName, fileType              string
	wavPCM                          []byte
	wavRate                         int
	wavErr                          error
}

func fakeServer(t *testing.T, status int, body string) (*httptest.Server, func() seen) {
	t.Helper()
	ch := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := seen{}
		got.method, got.path = r.Method, r.URL.Path
		got.auth = r.Header.Get("Authorization")
		got.contentType = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(10 << 20); err == nil {
			got.fields = r.MultipartForm.Value
			if fhs := r.MultipartForm.File["file"]; len(fhs) == 1 {
				got.fileName = fhs[0].Filename
				got.fileType = fhs[0].Header.Get("Content-Type")
				f, _ := fhs[0].Open()
				data, _ := io.ReadAll(f)
				f.Close()
				got.wavPCM, got.wavRate, got.wavErr = audio.DecodeWAV(data)
			}
		}
		select {
		case ch <- got:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() seen {
		select {
		case got := <-ch:
			return got
		case <-time.After(5 * time.Second):
			t.Fatal("fake server saw no request")
			return seen{}
		}
	}
}

func TestTranscribe(t *testing.T) {
	pcm := audio.Tone(300, 500, audio.MicRate, 0.3)
	tests := []struct {
		name       string
		apiKey     string
		baseSuffix string
		req        Request
		respBody   string
		wantFields map[string]string // "" value = must be absent
		wantText   string
		wantLang   string
	}{
		{
			name:     "all fields with auth",
			apiKey:   "sk-test",
			req:      Request{PCM: pcm, Language: "zh", Prompt: "以下是繁體中文的對話。"},
			respBody: `{"text": "  你好，我等一下到。 \n"}`,
			wantFields: map[string]string{
				"model": "whisper-test", "language": "zh", "prompt": "以下是繁體中文的對話。", "response_format": "json",
			},
			wantText: "你好，我等一下到。",
			wantLang: "zh",
		},
		{
			name:       "no auth, no language, no prompt, trailing slash",
			baseSuffix: "/",
			req:        Request{PCM: pcm},
			respBody:   `{"text":"hello"}`,
			wantFields: map[string]string{
				"model": "whisper-test", "response_format": "json", "language": "", "prompt": "",
			},
			wantText: "hello",
			wantLang: "",
		},
		{
			name:     "language from the response wins",
			req:      Request{PCM: pcm, Language: "zh"},
			respBody: `{"text":"hi there","language":"en","duration":1.2}`,
			wantText: "hi there",
			wantLang: "en",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, request := fakeServer(t, http.StatusOK, tt.respBody)
			c := New(Provider{Name: "local", BaseURL: srv.URL + "/v1" + tt.baseSuffix, Model: "whisper-test", APIKey: tt.apiKey}, nil)
			res, err := c.Transcribe(context.Background(), tt.req)
			if err != nil {
				t.Fatal(err)
			}
			got := request()
			if got.method != http.MethodPost || got.path != "/v1/audio/transcriptions" {
				t.Errorf("request = %s %s", got.method, got.path)
			}
			if !strings.HasPrefix(got.contentType, "multipart/form-data; boundary=") {
				t.Errorf("content type = %q", got.contentType)
			}
			wantAuth := ""
			if tt.apiKey != "" {
				wantAuth = "Bearer " + tt.apiKey
			}
			if got.auth != wantAuth {
				t.Errorf("Authorization = %q, want %q", got.auth, wantAuth)
			}
			for k, v := range tt.wantFields {
				vals, ok := got.fields[k]
				if v == "" {
					if ok {
						t.Errorf("field %s = %q, want absent", k, vals)
					}
					continue
				}
				if len(vals) != 1 || vals[0] != v {
					t.Errorf("field %s = %q, want %q", k, vals, v)
				}
			}
			if got.fileName != "audio.wav" || got.fileType != "audio/wav" {
				t.Errorf("file part = %q (%q)", got.fileName, got.fileType)
			}
			if got.wavErr != nil || got.wavRate != audio.MicRate || !bytes.Equal(got.wavPCM, tt.req.PCM) {
				t.Errorf("uploaded wav: rate %d, %d bytes, err %v", got.wavRate, len(got.wavPCM), got.wavErr)
			}
			if res.Text != tt.wantText || res.Language != tt.wantLang || res.Provider != "local" {
				t.Errorf("result = %+v, want text %q lang %q provider local", res, tt.wantText, tt.wantLang)
			}
			if res.Latency <= 0 {
				t.Errorf("latency = %v", res.Latency)
			}
		})
	}
}

func TestTranscribeErrors(t *testing.T) {
	long := strings.Repeat("e", 290) + "0123456789ABCDEFGHIJ"
	tests := []struct {
		name        string
		status      int
		body        string
		wantInErr   []string
		wantMissing string
		wantHTTP    int
	}{
		{"server error with long body", http.StatusInternalServerError, long, []string{"500", strings.Repeat("e", 290) + "0123456789"}, "ABCDEFGHIJ", 500},
		{"bad request", http.StatusBadRequest, `{"error":{"message":"bad model"}}`, []string{"400", "bad model"}, "", 400},
		{"not json", http.StatusOK, "hello", []string{"unexpected response", "hello"}, "", 0},
		{"json without text", http.StatusOK, `{"error":"nope"}`, []string{"unexpected response"}, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fakeServer(t, tt.status, tt.body)
			c := New(Provider{Name: "local", BaseURL: srv.URL}, nil)
			_, err := c.Transcribe(context.Background(), Request{PCM: audio.Silence(100, audio.MicRate)})
			if err == nil {
				t.Fatal("want error")
			}
			for _, s := range tt.wantInErr {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q does not contain %q", err, s)
				}
			}
			if tt.wantMissing != "" && strings.Contains(err.Error(), tt.wantMissing) {
				t.Errorf("error %q has more than 300 body bytes", err)
			}
			var he *HTTPError
			if tt.wantHTTP != 0 && (!errors.As(err, &he) || he.StatusCode != tt.wantHTTP) {
				t.Errorf("error %v is not an HTTPError %d", err, tt.wantHTTP)
			}
		})
	}
}

func TestTranscribeEmptyAudio(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	_, err := New(Provider{BaseURL: srv.URL}, nil).Transcribe(context.Background(), Request{})
	if !errors.Is(err, ErrEmptyAudio) || calls.Load() != 0 {
		t.Fatalf("err = %v, calls = %d", err, calls.Load())
	}
}

func TestTranscribeTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c := New(Provider{Name: "slow", BaseURL: srv.URL, Timeout: 100 * time.Millisecond}, srv.Client())
	start := time.Now()
	_, err := c.Transcribe(context.Background(), Request{PCM: audio.Silence(100, audio.MicRate)})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("timeout took %v", time.Since(start))
	}
}

func TestNewDefaults(t *testing.T) {
	c := New(Provider{Name: "x"}, nil)
	if c.p.Timeout != DefaultTimeout || c.hc != http.DefaultClient || c.Name() != "x" {
		t.Fatalf("defaults not applied: timeout %v", c.p.Timeout)
	}
}
