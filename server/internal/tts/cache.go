package tts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// Cache keeps synthesized PCM on disk, keyed by provider, model, voice and
// text. Use it for fixed phrases (reprompts, goodbyes). Disk errors are never
// fatal: a failed read falls through to the inner client and a failed write
// is ignored. It is safe for concurrent use.
type Cache struct {
	inner *Client
	dir   string
}

var _ Synthesizer = (*Cache)(nil)

// NewCache wraps inner with a cache under dir. dir "" disables caching.
func NewCache(inner *Client, dir string) *Cache {
	return &Cache{inner: inner, dir: dir}
}

// Name returns the inner provider name.
func (c *Cache) Name() string { return c.inner.Name() }

// Synthesize returns cached PCM for (provider, model, voice, text) or asks the
// inner client and stores the result.
func (c *Cache) Synthesize(ctx context.Context, text, voice string) ([]byte, error) {
	if c.dir == "" {
		return c.inner.Synthesize(ctx, text, voice)
	}
	if voice == "" {
		voice = c.inner.p.Voice
	}
	path := c.path(text, voice)
	if pcm, err := os.ReadFile(path); err == nil && len(pcm) > 0 && len(pcm)%2 == 0 {
		return pcm, nil
	}
	pcm, err := c.inner.Synthesize(ctx, text, voice)
	if err != nil {
		return nil, err
	}
	if len(pcm) > 0 {
		_ = writeAtomic(path, pcm)
	}
	return pcm, nil
}

// path is <dir>/<key[:2]>/<key>.pcm with key = hex(sha256(name|model|voice|text)).
func (c *Cache) path(text, voice string) string {
	sum := sha256.Sum256([]byte(c.inner.p.Name + "|" + c.inner.p.Model + "|" + voice + "|" + text))
	key := hex.EncodeToString(sum[:])
	return filepath.Join(c.dir, key[:2], key+".pcm")
}

// writeAtomic writes data to a temp file next to path and renames it into
// place, so readers never see a partial file.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}
