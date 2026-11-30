package apns

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/push"
)

func testKey(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	parsed, err := ParseKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestJWT(t *testing.T) {
	k := testKey(t)
	now := time.Unix(1_700_000_000, 0)
	tok, err := SignJWT(k, "KEY123", "TEAM123", now)
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyJWT(&k.PublicKey, tok) {
		t.Fatal("signature does not verify")
	}
	parts := strings.Split(tok, ".")
	h, _ := base64.RawURLEncoding.DecodeString(parts[0])
	c, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if string(h) != `{"alg":"ES256","kid":"KEY123"}` || string(c) != `{"iat":1700000000,"iss":"TEAM123"}` {
		t.Fatalf("header %s claims %s", h, c)
	}
}

func TestTokenCache(t *testing.T) {
	c := New(Config{Key: testKey(t), KeyID: "K", TeamID: "T"}, nil)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	a, _ := c.Token()
	now = now.Add(30 * time.Minute)
	b, _ := c.Token()
	now = now.Add(15 * time.Minute)
	d, _ := c.Token()
	if a != b || b == d {
		t.Fatal("token should be cached for 40 minutes and then refreshed")
	}
}

func TestPush(t *testing.T) {
	var calls atomic.Int32
	var gotHeaders http.Header
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		gotHeaders = r.Header.Clone()
		gotBody, _ = io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/bad"):
			w.WriteHeader(400)
			io.WriteString(w, `{"reason":"BadDeviceToken"}`)
		case strings.HasSuffix(r.URL.Path, "/expired") && n == 1:
			w.WriteHeader(403)
			io.WriteString(w, `{"reason":"ExpiredProviderToken"}`)
		default:
			w.WriteHeader(200)
		}
	}))
	defer srv.Close()
	c := New(Config{Key: testKey(t), KeyID: "K", TeamID: "T", BundleID: "com.example.agentcall", AckTimeout: 10 * time.Second,
		SandboxHost: srv.URL, ProductionHost: srv.URL}, srv.Client())
	p := push.Payload{V: 1, Type: "call", CallID: "c_1", Attempt: 1}

	if err := c.Push(context.Background(), push.Target{Token: "abcd", Env: "sandbox"}, p); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"Apns-Topic": "com.example.agentcall.voip", "Apns-Push-Type": "voip", "Apns-Priority": "10"} {
		if gotHeaders.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, gotHeaders.Get(k), want)
		}
	}
	if !strings.HasPrefix(gotHeaders.Get("Authorization"), "bearer ") || gotHeaders.Get("Apns-Expiration") == "" {
		t.Errorf("missing auth or expiration: %v", gotHeaders)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(gotBody, &body); err != nil || string(body["aps"]) != "{}" {
		t.Fatalf("body %s", gotBody)
	}

	err := c.Push(context.Background(), push.Target{Token: "bad"}, p)
	if !errors.Is(err, push.ErrBadToken) {
		t.Fatalf("want ErrBadToken, got %v", err)
	}

	calls.Store(0)
	if err := c.Push(context.Background(), push.Target{Token: "expired"}, p); err != nil {
		t.Fatalf("expired token should be refreshed and retried: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestPayloadLimit(t *testing.T) {
	p := push.Payload{V: 1, Type: "call", CallerName: strings.Repeat("x", 6000)}
	if _, err := p.Body(); err == nil {
		t.Fatal("expected size error")
	}
}
