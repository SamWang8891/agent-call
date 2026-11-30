// Package escalate sends out-of-band alerts when a call is missed (Bark).
package escalate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Bark posts a push to a Bark server URL like https://api.day.app/<key>.
type Bark struct {
	URL   string
	Level string // critical | timeSensitive | active | passive
	HC    *http.Client
}

func (b *Bark) Name() string { return "bark" }

func (b *Bark) Send(ctx context.Context, title, body string) error {
	if b.URL == "" {
		return fmt.Errorf("bark: no URL")
	}
	payload := map[string]any{"title": title, "body": body, "level": b.Level, "sound": "alarm", "call": "1"}
	if b.Level == "critical" {
		payload["volume"] = 10
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.URL, "/"), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	hc := b.HC
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("bark: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("bark: HTTP %d", resp.StatusCode)
	}
	return nil
}
