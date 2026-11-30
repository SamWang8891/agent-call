// Package auth holds the small crypto pieces: hashed API keys and device
// secrets, one-time pairing codes, per-call media tokens and webhook
// signatures. Only hashes of long-lived secrets are ever stored.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Hash returns the lowercase hex SHA-256 of s.
func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// NewSecret returns 32 random bytes, base64url without padding, with a prefix
// so leaked strings are recognizable ("rk_" API key, "ds_" device secret).
func NewSecret(prefix string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// BearerToken extracts the token from an Authorization header value.
func BearerToken(header string) string {
	const p = "bearer "
	if len(header) > len(p) && strings.EqualFold(header[:len(p)], p) {
		return strings.TrimSpace(header[len(p):])
	}
	return ""
}

// EqualHash compares two hex hashes in constant time.
func EqualHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Pairing codes: 8 chars from an alphabet without look-alikes, shown as XXXX-XXXX.
const pairAlphabet = "ABCDEFGHJKMNPQRSTVWXYZ23456789"

func NewPairCode() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, 0, 9)
	for i, v := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, pairAlphabet[int(v)%len(pairAlphabet)])
	}
	return string(out)
}

// NormalizePairCode uppercases and strips separators so "k7qf 3mzd" works.
func NormalizePairCode(code string) string {
	var sb strings.Builder
	for _, r := range strings.ToUpper(code) {
		if r == '-' || r == ' ' || r == '_' {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// HashPairCode hashes the normalized code.
func HashPairCode(code string) string { return Hash("pair:" + NormalizePairCode(code)) }

// Call tokens: base64url(call_id|device_id|exp) "." base64url(HMAC-SHA256(secret, first part)).

var ErrBadToken = errors.New("invalid call token")
var ErrExpiredToken = errors.New("expired call token")

func MakeCallToken(secret []byte, callID, deviceID string, exp time.Time) string {
	body := base64.RawURLEncoding.EncodeToString([]byte(callID + "|" + deviceID + "|" + strconv.FormatInt(exp.Unix(), 10)))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac(secret, body))
}

// CallToken is a verified token's content.
type CallToken struct {
	CallID   string
	DeviceID string
	Exp      time.Time
}

// ParseCallToken checks the signature and expiry. The caller still has to
// check that CallID matches the URL and that the call's own lifetime allows it.
func ParseCallToken(secret []byte, token string, now time.Time) (CallToken, error) {
	body, sig, ok := strings.Cut(token, ".")
	if !ok {
		return CallToken{}, ErrBadToken
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac(secret, body)) {
		return CallToken{}, ErrBadToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return CallToken{}, ErrBadToken
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 {
		return CallToken{}, ErrBadToken
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return CallToken{}, ErrBadToken
	}
	t := CallToken{CallID: parts[0], DeviceID: parts[1], Exp: time.Unix(exp, 0)}
	if now.After(t.Exp) {
		return t, ErrExpiredToken
	}
	return t, nil
}

// SignWebhook returns the X-AgentCall-Signature header value for body.
func SignWebhook(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// VerifyWebhook checks a signature header (for receivers and tests).
func VerifyWebhook(secret, body []byte, header string) bool {
	return hmac.Equal([]byte(SignWebhook(secret, body)), []byte(header))
}

func mac(secret []byte, body string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(body))
	return m.Sum(nil)
}

// FormatAPIKeyLine prints the YAML line for a new key.
func FormatAPIKeyLine(name, key string) string {
	return fmt.Sprintf("  - { name: %s, sha256: \"%s\" }", name, Hash(key))
}
