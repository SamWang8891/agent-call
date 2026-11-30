// Package tts is a client for OpenAI-compatible text-to-speech servers
// (speaches, openai-edge-tts, OpenAI, …) plus a disk cache for fixed phrases.
package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/audio"
)

// DefaultTimeout applies when Provider.Timeout is zero.
const DefaultTimeout = 60 * time.Second

// maxResponseBytes caps a speech response (about 20 minutes of 24 kHz PCM).
const maxResponseBytes = 64 << 20

// errorBodyBytes is how much of an error response ends up in the error.
const errorBodyBytes = 300

// Provider is one speech endpoint from the config file.
type Provider struct {
	Name       string
	BaseURL    string // e.g. "http://speaches:8000/v1"
	Model      string
	Voice      string        // used when Synthesize gets voice ""
	APIKey     string        // sent as a Bearer token when not empty
	Timeout    time.Duration // per Synthesize call; default 60 s
	FFmpegPath string        // "" = "ffmpeg" from PATH
	// Format "wav" asks for WAV from the start (its header carries the sample
	// rate); "" or "pcm" asks for raw 24 kHz PCM and falls back to WAV.
	Format string
}

// Synthesizer turns text into 24 kHz s16le mono PCM.
type Synthesizer interface {
	// Synthesize speaks text with voice ("" = the provider's voice).
	Synthesize(ctx context.Context, text, voice string) ([]byte, error)
}

// HTTPError is a non-2xx response from the provider.
type HTTPError struct {
	Provider   string
	StatusCode int
	Body       string // at most the first 300 bytes
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("tts %s: HTTP %d: %s", e.Provider, e.StatusCode, e.Body)
}

// Client calls POST {BaseURL}/audio/speech. It asks for raw PCM and, if the
// provider rejects that format, switches to WAV for good. It is safe for
// concurrent use.
type Client struct {
	p      Provider
	hc     *http.Client
	useWAV atomic.Bool
}

var _ Synthesizer = (*Client)(nil)

// New returns a client for p. A nil hc means http.DefaultClient; the timeout
// is applied through the request context either way.
func New(p Provider, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	if p.Timeout <= 0 {
		p.Timeout = DefaultTimeout
	}
	c := &Client{p: p, hc: hc}
	if strings.EqualFold(p.Format, "wav") {
		c.useWAV.Store(true)
	}
	return c
}

// Name returns the provider name.
func (c *Client) Name() string { return c.p.Name }

// Synthesize returns text spoken as 24 kHz s16le mono PCM. Blank text returns
// empty PCM without a request.
func (c *Client) Synthesize(ctx context.Context, text, voice string) ([]byte, error) {
	if strings.TrimSpace(text) == "" {
		return []byte{}, nil
	}
	if voice == "" {
		voice = c.p.Voice
	}
	ctx, cancel := context.WithTimeout(ctx, c.p.Timeout)
	defer cancel()

	if c.useWAV.Load() {
		return c.request(ctx, text, voice, "wav")
	}
	pcm, err := c.request(ctx, text, voice, "pcm")
	var he *HTTPError
	if !errors.As(err, &he) || (he.StatusCode != http.StatusBadRequest && he.StatusCode != http.StatusUnprocessableEntity) {
		return pcm, err
	}
	pcm, wavErr := c.request(ctx, text, voice, "wav")
	if wavErr != nil {
		return nil, fmt.Errorf("%w (after pcm was rejected: %v)", wavErr, err)
	}
	c.useWAV.Store(true)
	return pcm, nil
}

func (c *Client) request(ctx context.Context, text, voice, format string) ([]byte, error) {
	body, err := json.Marshal(struct {
		Model          string `json:"model"`
		Voice          string `json:"voice"`
		Input          string `json:"input"`
		ResponseFormat string `json:"response_format"`
	}{c.p.Model, voice, text, format})
	if err != nil {
		return nil, fmt.Errorf("tts %s: %w", c.p.Name, err)
	}
	url := strings.TrimRight(c.p.BaseURL, "/") + "/audio/speech"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("tts %s: %w", c.p.Name, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.p.APIKey)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tts %s: %w", c.p.Name, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("tts %s: reading response: %w", c.p.Name, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &HTTPError{Provider: c.p.Name, StatusCode: resp.StatusCode, Body: snippet(data)}
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("tts %s: response larger than %d bytes", c.p.Name, maxResponseBytes)
	}
	pcm, err := c.decode(ctx, data, resp.Header.Get("Content-Type"), format)
	if err != nil {
		return nil, fmt.Errorf("tts %s: %w", c.p.Name, err)
	}
	return pcm[:len(pcm)&^1], nil
}

// decode turns a response body into 24 kHz PCM. A WAV body is decoded and
// resampled whatever format was asked for. Raw PCM is passed through when
// "pcm" was asked and the body does not look like another format; everything
// else goes through ffmpeg.
func (c *Client) decode(ctx context.Context, data []byte, contentType, format string) ([]byte, error) {
	if len(data) == 0 {
		return []byte{}, nil
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType == "application/json" || strings.HasPrefix(mediaType, "text/") {
		return nil, fmt.Errorf("unexpected %s response: %s", mediaType, snippet(data))
	}
	if bytes.HasPrefix(data, []byte("RIFF")) {
		if pcm, rate, err := audio.DecodeWAV(data); err == nil {
			return audio.Resample(pcm, rate, audio.PlayRate), nil
		}
		// Not 16-bit PCM (float, 8-bit, …): ffmpeg can still read it.
	} else if format == "pcm" && !looksEncoded(data, mediaType) {
		return data, nil
	}
	return audio.FFmpegDecode(ctx, c.p.FFmpegPath, data, audio.PlayRate)
}

// looksEncoded reports whether a body sent for a "pcm" request is in fact a
// compressed format, judging by its media type or magic bytes.
func looksEncoded(data []byte, mediaType string) bool {
	switch mediaType {
	case "audio/mpeg", "audio/mp3", "audio/ogg", "audio/opus", "audio/aac",
		"audio/flac", "audio/x-flac", "audio/webm", "audio/mp4", "audio/x-m4a":
		return true
	}
	for _, magic := range []string{"ID3", "OggS", "fLaC"} {
		if bytes.HasPrefix(data, []byte(magic)) {
			return true
		}
	}
	return false
}

func snippet(b []byte) string {
	if len(b) > errorBodyBytes {
		b = b[:errorBodyBytes]
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
}
