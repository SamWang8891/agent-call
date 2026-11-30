package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

func TestLoadMics(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "in.wav")
	if err := os.WriteFile(p, audio.EncodeWAV(audio.Tone(440, 100, 8000, 0.5), 8000), 0o644); err != nil {
		t.Fatal(err)
	}
	clips, err := loadMics([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 1+micRepeat || len(clips[0]) != 3200 || !bytes.Equal(clips[0], clips[micRepeat]) {
		t.Fatalf("%d clips, first %d bytes", len(clips), len(clips[0]))
	}
	if _, err := loadMics([]string{filepath.Join(dir, "missing.wav")}); err == nil {
		t.Error("missing file accepted")
	}
	if clips, err := loadMics(nil); err != nil || clips != nil {
		t.Errorf("no mics = %v, %v", clips, err)
	}
}

func TestFakeDeviceFlags(t *testing.T) {
	t.Setenv("AGENTCALL_URL", "")
	var o, e bytes.Buffer
	for _, args := range [][]string{
		{"--decline", "--offline", "--server", "http://x"},
		{},
		{"--server", "http://x"},
		{"--server", "http://x", "--pair-code", "K7QF"},
		{"--server", "http://x", "stray"},
	} {
		if code := fakeDeviceMain(context.Background(), args, &o, &e); code != 64 {
			t.Errorf("%v: exit %d, want 64", args, code)
		}
	}
}

// TestFakeDeviceCommand pairs, takes one call, writes --out and exits after
// --count 1.
func TestFakeDeviceCommand(t *testing.T) {
	play := audio.Tone(330, 200, audio.PlayRate, 0.4)
	var paired map[string]any
	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/devices/pair", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&paired)
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"device_id":"d_01FAKE","device_secret":"ds_fake","name":"fake-phone"}`)
	})
	mux.HandleFunc("GET /v1/devices/d_01FAKE/fake-push", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ds_fake" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		body, _ := push.Payload{V: 1, Type: "call", CallID: "c_1", Attempt: 1, Mode: "announce", RingTimeoutS: 45,
			WSURL: "ws" + strings.TrimPrefix(srvURL, "http") + "/v1/media/c_1", CallToken: "tok"}.Body()
		fmt.Fprintf(w, "event: push\ndata: %s\n\n", body)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /v1/media/c_1", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		read := func() string {
			for {
				typ, b, err := c.Read(ctx)
				if err != nil {
					return ""
				}
				var m struct{ Type string }
				if typ == websocket.MessageText && json.Unmarshal(b, &m) == nil && m.Type != "ping" {
					return m.Type
				}
			}
		}
		write := func(s string) { _ = c.Write(ctx, websocket.MessageText, []byte(s)) }
		for _, want := range []string{"hello", "answered"} {
			if got := read(); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		}
		write(`{"type":"play_start","seq":1,"sample_rate":24000}`)
		_ = c.Write(ctx, websocket.MessageBinary, play[:4800])
		_ = c.Write(ctx, websocket.MessageBinary, play[4800:])
		write(`{"type":"play_end","seq":1}`)
		if got := read(); got != "playback_done" {
			t.Errorf("got %q, want playback_done", got)
		}
		write(`{"type":"hangup","reason":"completed"}`)
		read()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	out := filepath.Join(t.TempDir(), "got.wav")
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code := fakeDeviceMain(ctx, []string{"--server", srv.URL, "--pair-code", "K7QF-3MZD", "--name", "fake-phone",
		"--out", out, "--count", "1", "--answer-after", "10ms"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout.String(), stderr.String())
	}
	if paired["voip_token"] != "fake" || paired["apns_env"] != "sandbox" || paired["platform"] != "ios" || paired["code"] != "K7QF-3MZD" {
		t.Errorf("pair request = %v", paired)
	}
	for _, want := range []string{"AGENTCALL_DEVICE_ID=d_01FAKE", "AGENTCALL_DEVICE_SECRET=ds_fake", "call c_1 attempt 1: remote (completed)", "wrote 0.2 s of audio"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout.String())
		}
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	pcm, rate, err := audio.DecodeWAV(b)
	if err != nil || rate != audio.PlayRate || !bytes.Equal(pcm, play) {
		t.Fatalf("got.wav: rate %d, %d bytes, err %v", rate, len(pcm), err)
	}
}

func TestFakeDeviceRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"apns.driver is not fake"}}`)
	}))
	defer srv.Close()
	var o, e bytes.Buffer
	code := fakeDeviceMain(context.Background(), []string{"--server", srv.URL, "--device-id", "d_1", "--secret", "ds_1"}, &o, &e)
	if code != 1 || !strings.Contains(e.String(), "apns.driver is not fake") {
		t.Fatalf("exit %d, stderr %s", code, e.String())
	}
}
