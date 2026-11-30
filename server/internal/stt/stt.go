// Package stt is a client for OpenAI-compatible speech-to-text servers
// (speaches, OpenAI, Groq, …).
package stt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/audio"
)

// DefaultTimeout applies when Provider.Timeout is zero.
const DefaultTimeout = 60 * time.Second

// maxResponseBytes caps how much of a response body is read.
const maxResponseBytes = 1 << 20

// errorBodyBytes is how much of an error response ends up in the error.
const errorBodyBytes = 300

// ErrEmptyAudio is returned for a request without audio.
var ErrEmptyAudio = errors.New("stt: empty audio")

// Provider is one transcription endpoint from the config file.
type Provider struct {
	Name    string
	BaseURL string // e.g. "http://speaches:8000/v1"
	Model   string
	APIKey  string        // sent as a Bearer token when not empty
	Timeout time.Duration // per request; default 60 s
}

// Request is one utterance to transcribe.
type Request struct {
	PCM      []byte // 16 kHz s16le mono
	Language string // e.g. "zh"; omitted when empty
	Prompt   string // omitted when empty
}

// Result is a transcription.
type Result struct {
	Text     string // trimmed
	Language string // from the response, else Request.Language
	Provider string
	Latency  time.Duration
}

// Transcriber turns speech into text.
type Transcriber interface {
	Transcribe(ctx context.Context, req Request) (Result, error)
}

// HTTPError is a non-2xx response from the provider.
type HTTPError struct {
	Provider   string
	StatusCode int
	Body       string // at most the first 300 bytes
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("stt %s: HTTP %d: %s", e.Provider, e.StatusCode, e.Body)
}

// Client calls POST {BaseURL}/audio/transcriptions. It is safe for concurrent
// use.
type Client struct {
	p  Provider
	hc *http.Client
}

var _ Transcriber = (*Client)(nil)

// New returns a client for p. A nil hc means http.DefaultClient; the timeout
// is applied through the request context either way.
func New(p Provider, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	if p.Timeout <= 0 {
		p.Timeout = DefaultTimeout
	}
	return &Client{p: p, hc: hc}
}

// Name returns the provider name.
func (c *Client) Name() string { return c.p.Name }

// Transcribe sends req.PCM as a WAV file and returns the recognized text.
func (c *Client) Transcribe(ctx context.Context, req Request) (Result, error) {
	if len(req.PCM) < 2 {
		return Result{}, ErrEmptyAudio
	}
	body, contentType, err := c.multipartBody(req)
	if err != nil {
		return Result{}, fmt.Errorf("stt %s: %w", c.p.Name, err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.p.Timeout)
	defer cancel()
	url := strings.TrimRight(c.p.BaseURL, "/") + "/audio/transcriptions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("stt %s: %w", c.p.Name, err)
	}
	httpReq.Header.Set("Content-Type", contentType)
	httpReq.Header.Set("Accept", "application/json")
	if c.p.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.p.APIKey)
	}

	start := time.Now()
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return Result{}, fmt.Errorf("stt %s: %w", c.p.Name, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	latency := time.Since(start)
	if err != nil {
		return Result{}, fmt.Errorf("stt %s: reading response: %w", c.p.Name, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return Result{}, &HTTPError{Provider: c.p.Name, StatusCode: resp.StatusCode, Body: snippet(data)}
	}

	var parsed struct {
		Text     *string `json:"text"`
		Language string  `json:"language"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || parsed.Text == nil {
		return Result{}, fmt.Errorf("stt %s: unexpected response: %s", c.p.Name, snippet(data))
	}
	lang := parsed.Language
	if lang == "" {
		lang = req.Language
	}
	return Result{
		Text:     strings.TrimSpace(*parsed.Text),
		Language: lang,
		Provider: c.p.Name,
		Latency:  latency,
	}, nil
}

func (c *Client) multipartBody(req Request) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="audio.wav"`)
	h.Set("Content-Type", "audio/wav")
	part, err := w.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(audio.EncodeWAV(req.PCM, audio.MicRate)); err != nil {
		return nil, "", err
	}
	fields := [][2]string{
		{"model", c.p.Model},
		{"language", req.Language},
		{"prompt", req.Prompt},
		{"response_format", "json"},
	}
	for _, f := range fields {
		if f[1] == "" && f[0] != "model" {
			continue
		}
		if err := w.WriteField(f[0], f[1]); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

func snippet(b []byte) string {
	if len(b) > errorBodyBytes {
		b = b[:errorBodyBytes]
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
}
