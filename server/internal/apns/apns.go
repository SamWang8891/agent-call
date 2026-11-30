// Package apns sends VoIP pushes to Apple (HTTP/2 + ES256 provider token).
//
// It is a small net/http client instead of sideshow/apns2: the token, the
// headers and the error mapping are all we need, and it keeps the JWT code
// testable. See docs/decisions.md.
package apns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/push"
)

const (
	HostSandbox    = "https://api.sandbox.push.apple.com"
	HostProduction = "https://api.push.apple.com"

	tokenLifetime = 40 * time.Minute // Apple accepts 20–60 minutes
)

type Config struct {
	TeamID     string
	KeyID      string
	Key        *ecdsa.PrivateKey
	BundleID   string
	AckTimeout time.Duration // apns-expiration = now + AckTimeout + 20 s
	// Hosts can be overridden in tests.
	SandboxHost    string
	ProductionHost string
}

type Client struct {
	cfg Config
	hc  *http.Client
	now func() time.Time
	mu  sync.Mutex
	jwt string
	iat time.Time
}

// LoadKey reads an AuthKey_XXXX.p8 file.
func LoadKey(path string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseKey(b)
}

func ParseKey(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(pemBytes)
	if blk == nil {
		return nil, errors.New("apns key: no PEM block")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("apns key: %w", err)
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("apns key: not an ECDSA key")
	}
	return ek, nil
}

func New(cfg Config, hc *http.Client) *Client {
	if cfg.SandboxHost == "" {
		cfg.SandboxHost = HostSandbox
	}
	if cfg.ProductionHost == "" {
		cfg.ProductionHost = HostProduction
	}
	if hc == nil {
		hc = &http.Client{
			Timeout:   15 * time.Second,
			Transport: &http.Transport{ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 4, IdleConnTimeout: 5 * time.Minute},
		}
	}
	return &Client{cfg: cfg, hc: hc, now: time.Now}
}

// Token returns the cached provider JWT, refreshing it when it is old.
func (c *Client) Token() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.jwt != "" && now.Sub(c.iat) < tokenLifetime {
		return c.jwt, nil
	}
	tok, err := SignJWT(c.cfg.Key, c.cfg.KeyID, c.cfg.TeamID, now)
	if err != nil {
		return "", err
	}
	c.jwt, c.iat = tok, now
	return tok, nil
}

func (c *Client) invalidateToken() {
	c.mu.Lock()
	c.jwt = ""
	c.mu.Unlock()
}

// SignJWT makes an ES256 provider token: header {alg, kid}, claims {iss, iat}.
func SignJWT(key *ecdsa.PrivateKey, keyID, teamID string, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	h, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": keyID})
	cl, _ := json.Marshal(map[string]any{"iss": teamID, "iat": now.Unix()})
	signing := enc.EncodeToString(h) + "." + enc.EncodeToString(cl)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + enc.EncodeToString(sig), nil
}

// VerifyJWT checks an ES256 token against the public key (tests).
func VerifyJWT(pub *ecdsa.PublicKey, token string) bool {
	enc := base64.RawURLEncoding
	i := bytes.LastIndexByte([]byte(token), '.')
	if i < 0 {
		return false
	}
	sig, err := enc.DecodeString(token[i+1:])
	if err != nil || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256([]byte(token[:i]))
	return ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

// Error is an APNs rejection.
type Error struct {
	Status int
	Reason string
	APNsID string
}

func (e *Error) Error() string {
	return fmt.Sprintf("apns: %d %s", e.Status, e.Reason)
}

// Unwrap maps dead-token reasons to push.ErrBadToken.
func (e *Error) Unwrap() error {
	switch e.Reason {
	case "BadDeviceToken", "Unregistered", "DeviceTokenNotForTopic":
		return push.ErrBadToken
	}
	return nil
}

// Push implements push.Pusher.
func (c *Client) Push(ctx context.Context, t push.Target, p push.Payload) error {
	body, err := p.Body()
	if err != nil {
		return err
	}
	err = c.send(ctx, t, body)
	var ae *Error
	if errors.As(err, &ae) && (ae.Reason == "ExpiredProviderToken" || ae.Reason == "InvalidProviderToken") {
		c.invalidateToken()
		err = c.send(ctx, t, body)
	}
	return err
}

func (c *Client) send(ctx context.Context, t push.Target, body []byte) error {
	host := c.cfg.SandboxHost
	if t.Env == "production" {
		host = c.cfg.ProductionHost
	}
	tok, err := c.Token()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+t.Token, bytes.NewReader(body))
	if err != nil {
		return err
	}
	exp := c.now().Add(c.cfg.AckTimeout + 20*time.Second).Unix()
	req.Header.Set("authorization", "bearer "+tok)
	req.Header.Set("apns-topic", c.cfg.BundleID+".voip")
	req.Header.Set("apns-push-type", "voip")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", strconv.FormatInt(exp, 10))
	req.Header.Set("content-type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("apns request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	var r struct {
		Reason string `json:"reason"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = json.Unmarshal(b, &r)
	if r.Reason == "" {
		r.Reason = string(b)
	}
	return &Error{Status: resp.StatusCode, Reason: r.Reason, APNsID: resp.Header.Get("apns-id")}
}
