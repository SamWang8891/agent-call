package auth

import (
	"strings"
	"testing"
	"time"
)

func TestCallToken(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_700_000_000, 0)
	tok := MakeCallToken(secret, "c_1", "d_1", now.Add(time.Minute))

	tests := []struct {
		name    string
		token   string
		secret  []byte
		now     time.Time
		wantErr error
	}{
		{"valid", tok, secret, now, nil},
		{"expired", tok, secret, now.Add(2 * time.Minute), ErrExpiredToken},
		{"wrong secret", tok, []byte("another-secret-another-secret!!"), now, ErrBadToken},
		{"tampered body", "Y18yfGRfMXwxNzAwMDAwMDYw" + tok[strings.Index(tok, "."):], secret, now, ErrBadToken},
		{"no dot", "abc", secret, now, ErrBadToken},
		{"garbage sig", strings.Split(tok, ".")[0] + ".!!", secret, now, ErrBadToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct, err := ParseCallToken(tt.secret, tt.token, tt.now)
			if err != tt.wantErr {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (ct.CallID != "c_1" || ct.DeviceID != "d_1") {
				t.Fatalf("got %+v", ct)
			}
		})
	}
}

func TestPairCode(t *testing.T) {
	c := NewPairCode()
	if len(c) != 9 || c[4] != '-' {
		t.Fatalf("bad format %q", c)
	}
	if HashPairCode(c) != HashPairCode(strings.ToLower(strings.ReplaceAll(c, "-", " "))) {
		t.Fatal("normalization differs")
	}
}

func TestWebhookSignature(t *testing.T) {
	s := []byte("secret")
	body := []byte(`{"a":1}`)
	h := SignWebhook(s, body)
	if !strings.HasPrefix(h, "sha256=") || !VerifyWebhook(s, body, h) || VerifyWebhook(s, []byte(`{"a":2}`), h) {
		t.Fatal("signature mismatch")
	}
}

func TestBearer(t *testing.T) {
	for in, want := range map[string]string{"Bearer abc": "abc", "bearer  x ": "x", "Basic abc": "", "": ""} {
		if got := BearerToken(in); got != want {
			t.Errorf("BearerToken(%q) = %q, want %q", in, got, want)
		}
	}
}
