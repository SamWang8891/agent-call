package textproc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// isTerminator reports whether a sentence ends after r.
func isTerminator(r rune) bool {
	switch r {
	case '。', '！', '？', '!', '?', '；':
		return true
	}
	return false
}

// isClosing reports whether r closes a quote or bracket, so it stays with the
// sentence before it ("「好！」").
func isClosing(r rune) bool {
	return unicode.In(r, unicode.Pe, unicode.Pf)
}

// SplitSentences cuts text into sentences for TTS. It splits after any of
// 。！？!?； and on '\n', keeps the punctuation (and any closing quote or
// bracket right after it) with its sentence, trims spaces and drops empty
// pieces. A run of punctuation ("真的？！") is never split. A piece shorter
// than 2 runes is merged into the previous one (or into the next one when it
// comes first).
func SplitSentences(text string) []string {
	var raw []string
	start := 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == '\n':
			raw = append(raw, text[start:i])
			i += size
			start = i
		case isTerminator(r):
			i += size
			for i < len(text) {
				next, n := utf8.DecodeRuneInString(text[i:])
				if !isTerminator(next) && !isClosing(next) {
					break
				}
				i += n
			}
			raw = append(raw, text[start:i])
			start = i
		default:
			i += size
		}
	}
	raw = append(raw, text[start:])

	var out []string
	lead := "" // short pieces seen before the first full sentence
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if utf8.RuneCountInString(p) < 2 {
			if len(out) > 0 {
				out[len(out)-1] = joinPieces(out[len(out)-1], p)
			} else {
				lead = joinPieces(lead, p)
			}
			continue
		}
		if lead != "" {
			p = joinPieces(lead, p)
			lead = ""
		}
		out = append(out, p)
	}
	if lead != "" {
		out = append(out, lead)
	}
	return out
}

// joinPieces glues two pieces, with a space only between non-CJK text.
func joinPieces(a, b string) string {
	if a == "" {
		return b
	}
	last, _ := utf8.DecodeLastRuneInString(a)
	first, _ := utf8.DecodeRuneInString(b)
	if isWide(last) || isWide(first) {
		return a + b
	}
	return a + " " + b
}

// isWide reports whether r is CJK text or full-width punctuation, which is
// written without spaces around it.
func isWide(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) ||
		(r >= 0x3000 && r <= 0x303F) || // CJK symbols and punctuation
		(r >= 0xFF00 && r <= 0xFFEF) // half-width and full-width forms
}
