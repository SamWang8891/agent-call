// Package textproc holds text post-processing for speech: Chinese script
// conversion, sentence splitting for TTS and the STT hallucination filter.
package textproc

import (
	"fmt"
	"strings"
	"sync"

	"github.com/longbridgeapp/opencc"
)

// openCCConfigs are the conversions github.com/longbridgeapp/opencc accepts.
var openCCConfigs = map[string]bool{
	"s2t": true, "t2s": true,
	"s2tw": true, "tw2s": true,
	"s2twp": true, "tw2sp": true,
	"s2hk": true, "hk2s": true,
	"t2tw": true, "t2hk": true,
}

// Converter converts between Chinese scripts with OpenCC (for example "s2twp":
// Simplified to Traditional, Taiwan wording). The dictionaries load on first
// use. A Converter is safe for concurrent use; a nil *Converter passes text
// through.
type Converter struct {
	config string // "" = passthrough

	once sync.Once
	mu   sync.Mutex
	cc   *opencc.OpenCC
}

// NewConverter returns a converter for an OpenCC config name such as "s2twp".
// "" or "none" gives a passthrough converter. Unknown names return an error.
func NewConverter(config string) (*Converter, error) {
	name := strings.ToLower(strings.TrimSpace(config))
	if name == "" || name == "none" {
		return &Converter{}, nil
	}
	if !openCCConfigs[name] {
		return nil, fmt.Errorf("textproc: unknown opencc config %q", config)
	}
	return &Converter{config: name}, nil
}

// Config returns the OpenCC config name, or "" for a passthrough converter.
func (c *Converter) Config() string {
	if c == nil {
		return ""
	}
	return c.config
}

// Convert returns s converted. On any internal error it returns s unchanged.
func (c *Converter) Convert(s string) string {
	if c == nil || c.config == "" || s == "" {
		return s
	}
	c.once.Do(func() {
		if cc, err := opencc.New(c.config); err == nil {
			c.cc = cc
		}
	})
	if c.cc == nil {
		return s
	}
	return c.convert(s)
}

func (c *Converter) convert(s string) (out string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		if recover() != nil {
			out = s
		}
	}()
	res, err := c.cc.Convert(s)
	if err != nil {
		return s
	}
	return res
}

// ConvertForLanguage converts s only when language starts with "zh" (any
// case), for example "zh", "zh-TW" or "ZH". A nil c passes s through.
func ConvertForLanguage(c *Converter, language, s string) string {
	if c == nil || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(language)), "zh") {
		return s
	}
	return c.Convert(s)
}
