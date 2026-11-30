package textproc

import (
	"strings"
	"unicode"
)

// DefaultBlocklist holds fake captions Whisper often produces on silence or
// noise. Matching ignores whitespace, punctuation, symbols and case.
var DefaultBlocklist = []string{
	"謝謝觀看",
	"謝謝收看",
	"謝謝大家",
	"字幕由Amara.org社區提供",
	"字幕由Amara.org社区提供",
	"請不吝點贊 訂閱 轉發 打賞支持明鏡與點點欄目",
	"请不吝点赞 订阅 转发 打赏支持明镜与点点栏目",
	"Thank you for watching",
	"Thanks for watching",
}

// HallucinationFilter recognizes STT results that are known hallucinations.
// It is read-only after construction and safe for concurrent use.
type HallucinationFilter struct {
	entries []string // normalized, non-empty
}

// NewHallucinationFilter builds a filter from blocklist entries. Pass
// DefaultBlocklist for the built-in list; nil gives a filter that only matches
// empty text.
func NewHallucinationFilter(blocklist []string) *HallucinationFilter {
	f := &HallucinationFilter{}
	seen := map[string]bool{}
	for _, b := range blocklist {
		n := normalizeForMatch(b)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		f.entries = append(f.entries, n)
	}
	return f
}

// Match reports whether text is a hallucination: after dropping whitespace,
// punctuation and symbols and lowercasing, it is empty, equal to a blocklist
// entry, or that entry repeated.
func (f *HallucinationFilter) Match(text string) bool {
	n := normalizeForMatch(text)
	if n == "" {
		return true
	}
	if f == nil {
		return false
	}
	for _, e := range f.entries {
		if isRepeatOf(n, e) {
			return true
		}
	}
	return false
}

func normalizeForMatch(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) ||
			unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// isRepeatOf reports whether s is unit repeated one or more times.
func isRepeatOf(s, unit string) bool {
	if len(s) < len(unit) || len(s)%len(unit) != 0 {
		return false
	}
	for i := 0; i < len(s); i += len(unit) {
		if s[i:i+len(unit)] != unit {
			return false
		}
	}
	return true
}
