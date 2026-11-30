// Package client is the Go client of the agentcall REST API (api/openapi.yaml).
// The CLI, the stdio MCP server, agentcall fake-device and the end-to-end tests
// use it.
//
// Blocking requests (POST /v1/calls?wait=true, turns) and SSE streams last
// minutes, so the HTTP client has no timeout: bound each call with a context
// deadline instead.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/SamWang8891/agent-call/server/internal/model"
)

// Client calls one agentcall server. It is safe for concurrent use.
type Client struct {
	baseURL  string
	token    string
	deviceID string

	// HTTP sends every request. It must not have a Timeout (see the package
	// doc). New and NewDevice set a fresh client; tests may replace it.
	HTTP *http.Client
	// UserAgent is sent when not empty.
	UserAgent string
}

// New returns a client that authenticates with a caller API key.
func New(baseURL, apiKey string) *Client {
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), token: apiKey, HTTP: &http.Client{}}
}

// NewDevice returns a client that authenticates as a paired device with its
// device secret (token update, test call, fake push, GET of its own device).
// Methods that take a device id use deviceID when they get "".
func NewDevice(baseURL, deviceID, secret string) *Client {
	c := New(baseURL, secret)
	c.deviceID = deviceID
	return c
}

// BaseURL returns the server URL without a trailing slash.
func (c *Client) BaseURL() string { return c.baseURL }

// DeviceID returns the device id given to NewDevice ("" for New).
func (c *Client) DeviceID() string { return c.deviceID }

// APIError is a non-2xx answer. Code and Message come from the Error schema;
// Code is "" when the body was not a agentcall error.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("agentcall: HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("agentcall: %s (HTTP %d): %s", e.Code, e.Status, e.Message)
}

// ErrorCode returns the API error code inside err, or "".
func ErrorCode(err error) string {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// ErrStreamClosed is reported by Events and FakePush when the server closed
// the stream before its natural end.
var ErrStreamClosed = errors.New("agentcall: event stream closed by the server")

// StartCall starts a call (POST /v1/calls). With wait the request blocks until
// the first turn has a result or the call ends, at most waitS seconds
// (waitS <= 0 = server default).
func (c *Client) StartCall(ctx context.Context, req model.CallRequest, wait bool, waitS int) (*model.CallOutcome, error) {
	q := url.Values{}
	if wait {
		q.Set("wait", "true")
		if waitS > 0 {
			q.Set("wait_s", strconv.Itoa(waitS))
		}
	}
	var out model.CallOutcome
	if err := c.do(ctx, http.MethodPost, "/v1/calls", q, req, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetCall returns the call with every turn (GET /v1/calls/{id}).
func (c *Client) GetCall(ctx context.Context, callID string) (*model.Call, error) {
	var out model.Call
	if err := c.do(ctx, http.MethodGet, "/v1/calls/"+url.PathEscape(callID), nil, nil, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// Turn sends the next turn of a converse call. It blocks until the turn has
// a result unless async, at most waitS seconds (waitS <= 0 = server default).
func (c *Client) Turn(ctx context.Context, callID string, t model.Turn, async bool, waitS int) (*model.TurnOutcome, error) {
	q := url.Values{}
	if async {
		q.Set("async", "true")
	} else if waitS > 0 {
		q.Set("wait_s", strconv.Itoa(waitS))
	}
	var out model.TurnOutcome
	if err := c.do(ctx, http.MethodPost, "/v1/calls/"+url.PathEscape(callID)+"/turn", q, t, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// Hangup ends the call, saying say first when it is not nil.
func (c *Client) Hangup(ctx context.Context, callID string, say *model.Say) (*model.CallOutcome, error) {
	var out model.CallOutcome
	if err := c.do(ctx, http.MethodPost, "/v1/calls/"+url.PathEscape(callID)+"/hangup", nil, model.HangupRequest{Say: say}, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// DownloadRecording returns a recording as a WAV file. ref is a recording id
// (r_…), its file name (r_….wav) or the audio_url of a turn result. The file
// is always fetched from this client's server, so the API key never goes to
// another host.
func (c *Client) DownloadRecording(ctx context.Context, ref string) ([]byte, error) {
	name := ref
	if u, err := url.Parse(ref); err == nil && u.Path != "" {
		name = path.Base(u.Path)
	}
	name = strings.TrimSuffix(name, ".wav")
	if name == "" || name == "." || name == "/" {
		return nil, fmt.Errorf("agentcall: bad recording reference %q", ref)
	}
	resp, err := c.send(ctx, http.MethodGet, "/v1/recordings/"+url.PathEscape(name)+".wav", nil, nil, true, "audio/wav")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// ListDevices lists the paired devices.
func (c *Client) ListDevices(ctx context.Context) ([]model.Device, error) {
	var out model.DeviceList
	if err := c.do(ctx, http.MethodGet, "/v1/devices", nil, nil, &out, true); err != nil {
		return nil, err
	}
	return out.Devices, nil
}

// GetDevice returns one device ("" = the NewDevice id).
func (c *Client) GetDevice(ctx context.Context, deviceID string) (*model.Device, error) {
	var out model.Device
	if err := c.do(ctx, http.MethodGet, c.devicePath(deviceID, ""), nil, nil, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteDevice removes a device.
func (c *Client) DeleteDevice(ctx context.Context, deviceID string) error {
	return c.do(ctx, http.MethodDelete, c.devicePath(deviceID, ""), nil, nil, nil, true)
}

// CreatePairCode creates a one-time pairing code for a device name.
func (c *Client) CreatePairCode(ctx context.Context, name string) (*model.PairCodeResponse, error) {
	var out model.PairCodeResponse
	if err := c.do(ctx, http.MethodPost, "/v1/devices/pair-codes", nil, model.PairCodeRequest{Name: name}, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// Pair registers a device with a pairing code. It sends no credentials.
func (c *Client) Pair(ctx context.Context, req model.PairRequest) (*model.PairResponse, error) {
	var out model.PairResponse
	if err := c.do(ctx, http.MethodPost, "/v1/devices/pair", nil, req, &out, false); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateToken stores a new push token ("" device id = the NewDevice id).
func (c *Client) UpdateToken(ctx context.Context, deviceID string, u model.TokenUpdate) error {
	return c.do(ctx, http.MethodPut, c.devicePath(deviceID, "/token"), nil, u, nil, true)
}

// TestCall asks for a test call to the device ("" = the NewDevice id).
func (c *Client) TestCall(ctx context.Context, deviceID string, req model.TestCallRequest) (*model.TestCallResponse, error) {
	var out model.TestCallResponse
	if err := c.do(ctx, http.MethodPost, c.devicePath(deviceID, "/test-call"), nil, req, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// Callback starts a callback session (the app's 「回撥未接來電」).
func (c *Client) Callback(ctx context.Context, deviceID string) (*model.CallbackResponse, error) {
	var out model.CallbackResponse
	if err := c.do(ctx, http.MethodPost, c.devicePath(deviceID, "/callback"), nil, struct{}{}, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

// Agents lists the agents the user can call.
func (c *Client) Agents(ctx context.Context, deviceID string) ([]model.AgentInfo, error) {
	var out model.AgentList
	if err := c.do(ctx, http.MethodGet, c.devicePath(deviceID, "/agents"), nil, nil, &out, true); err != nil {
		return nil, err
	}
	return out.Agents, nil
}

// Dial starts a call to an agent (the app's 「打給 Hermes」).
func (c *Client) Dial(ctx context.Context, deviceID, agent string) (*model.DialResponse, error) {
	var out model.DialResponse
	if err := c.do(ctx, http.MethodPost, c.devicePath(deviceID, "/dial"), nil, model.DialRequest{Agent: agent}, &out, true); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) devicePath(deviceID, suffix string) string {
	if deviceID == "" {
		deviceID = c.deviceID
	}
	return "/v1/devices/" + url.PathEscape(deviceID) + suffix
}

// do sends a JSON request and decodes a JSON answer into out (nil = discard).
func (c *Client) do(ctx context.Context, method, p string, q url.Values, body, out any, auth bool) error {
	resp, err := c.send(ctx, method, p, q, body, auth, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("agentcall: decoding %s %s answer: %w", method, p, err)
	}
	return nil
}

// send performs a request and turns any non-2xx answer into an *APIError.
// The caller closes the body of a successful response.
func (c *Client) send(ctx context.Context, method, p string, q url.Values, body any, auth bool, accept string) (*http.Response, error) {
	u := c.baseURL + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if auth && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		return nil, parseError(resp)
	}
	return resp, nil
}

func parseError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &APIError{Status: resp.StatusCode}
	var body model.ErrorBody
	if json.Unmarshal(b, &body) == nil && body.Error.Code != "" {
		e.Code = body.Error.Code
		e.Message = body.Error.Message
		return e
	}
	e.Message = strings.TrimSpace(string(b))
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	return e
}

// Expect values: the shorthand the CLI and the MCP tools use for "what do
// you want back from the user".
const (
	ExpectNone  = "none"
	ExpectAck   = "ack"
	ExpectText  = "text"
	ExpectVoice = "voice"
)

// ApplyExpect sets Mode, Ack and Listen on req from an expect value
// ("" = text): none → announce; ack → announce with ack; text → text;
// voice → voice returning audio. A non-empty mode then overrides the mode
// (ack is kept only for announce, listen only for modes that listen).
func ApplyExpect(req *model.CallRequest, expect, mode string) error {
	switch expect {
	case ExpectNone:
		req.Mode = model.ModeAnnounce
	case ExpectAck:
		req.Mode = model.ModeAnnounce
		req.Ack = true
	case ExpectText, "":
		req.Mode = model.ModeText
	case ExpectVoice:
		req.Mode = model.ModeVoice
		req.Listen = &model.Listen{Return: []string{"audio"}}
	default:
		return fmt.Errorf("expect must be none, ack, text or voice (got %q)", expect)
	}
	if mode == "" {
		return nil
	}
	switch mode {
	case model.ModeAnnounce, model.ModeVoice, model.ModeText, model.ModeConverse:
	default:
		return fmt.Errorf("mode must be announce, voice, text or converse (got %q)", mode)
	}
	req.Mode = mode
	if mode != model.ModeAnnounce {
		req.Ack = false
	} else {
		req.Listen = nil
	}
	return nil
}
