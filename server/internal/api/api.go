// Package api is the HTTP surface: REST + SSE (api/openapi.yaml), the media
// WebSocket entry point, /mcp, /healthz and /metrics.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/auth"
	"github.com/SamWang8891/agent-call/server/internal/call"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/events"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/metrics"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/push"
	"github.com/SamWang8891/agent-call/server/internal/store"
)

type Server struct {
	Config  *config.Config
	Store   *store.Store
	Engine  *call.Engine
	Hub     *media.Hub
	Bus     *events.Bus
	Fake    *push.Fake // non-nil only with apns.driver=fake
	Metrics *metrics.Metrics
	Log     *slog.Logger
	Version string
	// MCP builds the /mcp handler for one API key (nil = /mcp disabled).
	MCP func(b *Backend) http.Handler

	keys      map[string]string // sha256 → name
	pairFails pairLimiter
}

type ctxKey int

const keyNameCtx ctxKey = 1

// Handler returns the router.
func (s *Server) Handler() http.Handler {
	s.keys = s.Config.APIKeyNameByHash()
	mux := http.NewServeMux()

	mux.HandleFunc("POST /v1/calls", s.apiKey(s.createCall))
	mux.HandleFunc("GET /v1/calls/{id}", s.apiKey(s.getCall))
	mux.HandleFunc("GET /v1/calls/{id}/events", s.apiKey(s.callEvents))
	mux.HandleFunc("POST /v1/calls/{id}/turn", s.apiKey(s.postTurn))
	mux.HandleFunc("POST /v1/calls/{id}/hangup", s.apiKey(s.hangup))
	mux.HandleFunc("GET /v1/recordings/{file}", s.apiKey(s.recording))

	mux.HandleFunc("GET /v1/devices", s.apiKey(s.listDevices))
	mux.HandleFunc("POST /v1/devices/pair-codes", s.apiKey(s.createPairCode))
	mux.HandleFunc("POST /v1/devices/pair", s.pair)
	mux.HandleFunc("GET /v1/devices/{id}", s.getDevice)
	mux.HandleFunc("DELETE /v1/devices/{id}", s.apiKey(s.deleteDevice))
	mux.HandleFunc("PUT /v1/devices/{id}/token", s.deviceAuth(s.updateToken))
	mux.HandleFunc("POST /v1/devices/{id}/test-call", s.deviceAuth(s.testCall))
	mux.HandleFunc("POST /v1/devices/{id}/callback", s.deviceAuth(s.callback))
	mux.HandleFunc("GET /v1/devices/{id}/agents", s.deviceAuth(s.listAgents))
	mux.HandleFunc("POST /v1/devices/{id}/dial", s.deviceAuth(s.dial))
	mux.HandleFunc("GET /v1/devices/{id}/fake-push", s.deviceAuth(s.fakePush))

	mux.HandleFunc("GET /v1/media/{id}", s.media)

	if s.MCP != nil {
		mux.HandleFunc("/mcp", s.apiKey(s.mcp))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "version": s.Version})
	})
	mux.Handle("GET /metrics", s.Metrics.Handler())
	return s.logRequests(mux)
}

// ---- middleware ----

func (s *Server) apiKey(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, ok := s.keys[auth.Hash(auth.BearerToken(r.Header.Get("Authorization")))]
		if !ok {
			writeErr(w, &call.Error{Status: 401, Code: "unauthorized", Message: "missing or unknown API key"})
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), keyNameCtx, name)))
	}
}

func keyName(r *http.Request) string {
	n, _ := r.Context().Value(keyNameCtx).(string)
	return n
}

// deviceAuth checks the device secret for the {id} in the path.
func (s *Server) deviceAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.deviceFromSecret(r); !ok {
			writeErr(w, &call.Error{Status: 401, Code: "unauthorized", Message: "missing or wrong device secret"})
			return
		}
		h(w, r)
	}
}

func (s *Server) deviceFromSecret(r *http.Request) (*store.Device, bool) {
	tok := auth.BearerToken(r.Header.Get("Authorization"))
	if tok == "" {
		return nil, false
	}
	d, err := s.Store.GetDevice(r.Context(), r.PathValue("id"))
	if err != nil || !auth.EqualHash(d.SecretHash, auth.Hash(tok)) {
		return nil, false
	}
	return d, true
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		// Never log query strings: the media URL carries the call token.
		s.Log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "ms", time.Since(start).Milliseconds())
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var ce *call.Error
	if errors.As(err, &ce) {
		writeJSON(w, ce.Status, model.ErrorBody{Error: model.ErrorDetail{Code: ce.Code, Message: ce.Message}})
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, 499, model.ErrorBody{Error: model.ErrorDetail{Code: "internal", Message: "request cancelled"}})
		return
	}
	writeJSON(w, 500, model.ErrorBody{Error: model.ErrorDetail{Code: "internal", Message: err.Error()}})
}

func badRequest(format string, a ...any) error {
	return &call.Error{Status: 400, Code: "invalid_request", Message: fmt.Sprintf(format, a...)}
}

func decode(r *http.Request, v any, limit int64) error {
	body := http.MaxBytesReader(nil, r.Body, limit)
	dec := json.NewDecoder(body)
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return badRequest("empty body")
		}
		return badRequest("bad JSON: %v", err)
	}
	return nil
}

func queryBool(r *http.Request, k string) bool {
	v, _ := strconv.ParseBool(r.URL.Query().Get(k))
	return v
}

func queryInt(r *http.Request, k string, def, lo, hi int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(k))
	if err != nil {
		return def
	}
	return max(lo, min(hi, v))
}

// ---- calls ----

const callBodyLimit = 16 << 20 // audio_base64 can be large

func (s *Server) createCall(w http.ResponseWriter, r *http.Request) {
	var req model.CallRequest
	if err := decode(r, &req, callBodyLimit); err != nil {
		writeErr(w, err)
		return
	}
	out, status, err := s.startCall(r.Context(), keyName(r), req, queryBool(r, "wait"), queryInt(r, "wait_s", 180, 1, 900))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, out)
}

func (s *Server) startCall(ctx context.Context, key string, req model.CallRequest, wait bool, waitS int) (*model.CallOutcome, int, error) {
	id, err := s.Engine.StartCall(ctx, key, req, call.StartOptions{})
	if err != nil {
		return nil, 0, err
	}
	if !wait {
		out, err := s.Engine.Outcome(ctx, id)
		if err != nil {
			return nil, 0, err
		}
		return out, http.StatusAccepted, nil
	}
	out, done, err := s.Engine.WaitFirst(ctx, id, time.Duration(waitS)*time.Second)
	if err != nil {
		return nil, 0, err
	}
	if done {
		return out, http.StatusOK, nil
	}
	return out, http.StatusAccepted, nil
}

func (s *Server) getCall(w http.ResponseWriter, r *http.Request) {
	c, err := s.Engine.GetCall(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) postTurn(w http.ResponseWriter, r *http.Request) {
	var t model.Turn
	if err := decode(r, &t, callBodyLimit); err != nil {
		writeErr(w, err)
		return
	}
	out, status, err := s.submitTurn(r.Context(), r.PathValue("id"), t, queryBool(r, "async"), queryInt(r, "wait_s", 180, 1, 900))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, out)
}

func (s *Server) submitTurn(ctx context.Context, callID string, t model.Turn, async bool, waitS int) (*model.TurnOutcome, int, error) {
	idx, err := s.Engine.SubmitTurn(ctx, callID, t)
	if err != nil {
		return nil, 0, err
	}
	if async {
		out, err := s.Engine.TurnOutcome(ctx, callID, idx)
		if err != nil {
			return nil, 0, err
		}
		return out, http.StatusAccepted, nil
	}
	out, done, err := s.Engine.WaitTurn(ctx, callID, idx, time.Duration(waitS)*time.Second)
	if err != nil {
		return nil, 0, err
	}
	if done {
		return out, http.StatusOK, nil
	}
	return out, http.StatusAccepted, nil
}

func (s *Server) hangup(w http.ResponseWriter, r *http.Request) {
	var req model.HangupRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req, callBodyLimit); err != nil {
			writeErr(w, err)
			return
		}
	}
	out, err := s.doHangup(r.Context(), r.PathValue("id"), req.Say)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) doHangup(ctx context.Context, callID string, say *model.Say) (*model.CallOutcome, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := s.Engine.Hangup(ctx, callID, say); err != nil {
		return nil, err
	}
	return s.Engine.Outcome(ctx, callID)
}

func (s *Server) callEvents(w http.ResponseWriter, r *http.Request) {
	callID := r.PathValue("id")
	c, err := s.Store.GetCall(r.Context(), callID)
	if err != nil {
		writeErr(w, &call.Error{Status: 404, Code: "not_found", Message: "call not found"})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, errors.New("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	fl.Flush() // clients return from their request once headers arrive

	live, cancel := s.Bus.Subscribe(callID)
	defer cancel()
	past, _ := s.Bus.Replay(r.Context(), callID, 0)
	var last int64
	writeEv := func(ev events.Stored) bool {
		data, _ := json.Marshal(ev.Event)
		fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Event.Event, data)
		fl.Flush()
		return ev.Event.Event == model.EvEnded
	}
	for _, ev := range past {
		last = ev.ID
		if writeEv(ev) {
			return
		}
	}
	if c.Status == model.StatusEnded {
		return // ended and its events were purged
	}
	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	for {
		select {
		case ev := <-live:
			if ev.ID <= last {
				continue
			}
			if writeEv(ev) {
				return
			}
		case <-keep.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

var recordingFile = regexp.MustCompile(`^(r_[0-9A-Z]{26})\.wav$`)

func (s *Server) recording(w http.ResponseWriter, r *http.Request) {
	m := recordingFile.FindStringSubmatch(r.PathValue("file"))
	if m == nil {
		writeErr(w, &call.Error{Status: 404, Code: "not_found", Message: "recording not found"})
		return
	}
	rec, err := s.Store.GetRecording(r.Context(), m[1])
	if err != nil {
		writeErr(w, &call.Error{Status: 404, Code: "not_found", Message: "recording not found"})
		return
	}
	f, err := os.Open(rec.Path)
	if err != nil {
		writeErr(w, &call.Error{Status: 404, Code: "not_found", Message: "recording file is gone"})
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "audio/wav")
	http.ServeContent(w, r, m[0], rec.CreatedAt, f)
}

// ---- devices ----

var deviceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func (s *Server) deviceView(d *store.Device) model.Device {
	v := model.Device{
		ID: d.ID, Name: d.Name, Platform: d.Platform, APNsEnv: d.PushEnv,
		CreatedAt: d.CreatedAt, LastSeenAt: d.LastSeenAt, Busy: s.Engine.IsDeviceBusy(d.ID),
	}
	if d.PushToken != "" {
		p := d.PushToken
		if len(p) > 8 {
			p = p[:8]
		}
		v.TokenPrefix = &p
	}
	if d.AppVersion != "" {
		v.AppVersion = model.Ptr(d.AppVersion)
	}
	return v
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := s.Store.ListDevices(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	out := model.DeviceList{Devices: []model.Device{}}
	for _, d := range devs {
		out.Devices = append(out.Devices, s.deviceView(d))
	}
	writeJSON(w, 200, out)
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	_, keyOK := s.keys[auth.Hash(auth.BearerToken(r.Header.Get("Authorization")))]
	dev, devOK := s.deviceFromSecret(r)
	if !keyOK && !devOK {
		writeErr(w, &call.Error{Status: 401, Code: "unauthorized", Message: "API key or device secret required"})
		return
	}
	if dev == nil {
		d, err := s.Store.GetDevice(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, &call.Error{Status: 404, Code: "device_not_found", Message: "device not found"})
			return
		}
		dev = d
	}
	writeJSON(w, 200, s.deviceView(dev))
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteDevice(r.Context(), r.PathValue("id")); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, &call.Error{Status: 404, Code: "device_not_found", Message: "device not found"})
			return
		}
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const pairCodeTTL = 10 * time.Minute

func (s *Server) createPairCode(w http.ResponseWriter, r *http.Request) {
	var req model.PairCodeRequest
	if err := decode(r, &req, 4096); err != nil {
		writeErr(w, err)
		return
	}
	if !deviceName.MatchString(req.Name) {
		writeErr(w, badRequest("name must be lowercase letters, digits and dashes (e.g. sam-iphone)"))
		return
	}
	code := auth.NewPairCode()
	exp := time.Now().Add(pairCodeTTL)
	if err := s.Store.InsertPairCode(r.Context(), auth.HashPairCode(code), req.Name, exp); err != nil {
		writeErr(w, err)
		return
	}
	q := url.Values{}
	q.Set("server", strings.TrimRight(s.Config.PublicBaseURL, "/"))
	q.Set("code", code)
	q.Set("name", req.Name)
	writeJSON(w, 201, model.PairCodeResponse{Code: code, Name: req.Name, ExpiresAt: exp.UTC(), PairURL: "agentcall://pair?" + q.Encode()})
}

var pushToken = regexp.MustCompile(`^[0-9A-Za-z]{1,200}$`)

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	if !s.pairFails.allow() {
		writeErr(w, &call.Error{Status: 429, Code: "rate_limited", Message: "too many failed pairing attempts, wait a few minutes"})
		return
	}
	var req model.PairRequest
	if err := decode(r, &req, 8192); err != nil {
		writeErr(w, err)
		return
	}
	if req.Platform == "" {
		req.Platform = "ios"
	}
	switch {
	case !deviceName.MatchString(req.Name):
		writeErr(w, badRequest("name must be lowercase letters, digits and dashes"))
		return
	case req.Platform != "ios" && req.Platform != "android":
		writeErr(w, badRequest("platform must be ios or android"))
		return
	case req.APNsEnv != "sandbox" && req.APNsEnv != "production":
		writeErr(w, badRequest("apns_env must be sandbox or production"))
		return
	case !pushToken.MatchString(req.VoIPToken):
		writeErr(w, badRequest("voip_token must be the hex push token"))
		return
	}
	secret := auth.NewSecret("ds_")
	now := time.Now()
	d := &store.Device{
		ID: ids.New(ids.Device), Name: req.Name, Platform: req.Platform, PushToken: strings.ToLower(req.VoIPToken),
		PushEnv: req.APNsEnv, SecretHash: auth.Hash(secret), AppVersion: req.AppVersion, CreatedAt: now, LastSeenAt: &now,
	}
	if err := s.Store.PairDevice(r.Context(), auth.HashPairCode(req.Code), d, now); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.pairFails.fail()
			writeErr(w, &call.Error{Status: 401, Code: "invalid_pair_code", Message: "unknown, used or expired pairing code (or it was made for another name)"})
			return
		}
		writeErr(w, err)
		return
	}
	s.Log.Info("device paired", "device_id", d.ID, "name", d.Name, "env", d.PushEnv)
	writeJSON(w, 201, model.PairResponse{DeviceID: d.ID, DeviceSecret: secret, Name: d.Name})
}

func (s *Server) updateToken(w http.ResponseWriter, r *http.Request) {
	var req model.TokenUpdate
	if err := decode(r, &req, 8192); err != nil {
		writeErr(w, err)
		return
	}
	if !pushToken.MatchString(req.VoIPToken) {
		writeErr(w, badRequest("voip_token must be the hex push token"))
		return
	}
	if req.APNsEnv != "" && req.APNsEnv != "sandbox" && req.APNsEnv != "production" {
		writeErr(w, badRequest("apns_env must be sandbox or production"))
		return
	}
	if err := s.Store.UpdateDeviceToken(r.Context(), r.PathValue("id"), strings.ToLower(req.VoIPToken), req.APNsEnv, req.AppVersion, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testCall(w http.ResponseWriter, r *http.Request) {
	var req model.TestCallRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req, 4096); err != nil {
			writeErr(w, err)
			return
		}
	}
	delay := 5
	if req.DelayS != nil {
		delay = max(0, min(60, *req.DelayS))
	}
	id, at, err := s.Engine.StartTestCall(r.Context(), r.PathValue("id"), time.Duration(delay)*time.Second, req.Mode)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 202, model.TestCallResponse{CallID: id, RingAt: at.UTC()})
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	out, err := s.Engine.StartCallback(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, out)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	out := model.AgentList{Agents: []model.AgentInfo{}}
	for _, a := range s.Engine.Agents() {
		out.Agents = append(out.Agents, model.AgentInfo{ID: a.ID, Name: a.Name})
	}
	writeJSON(w, 200, out)
}

func (s *Server) dial(w http.ResponseWriter, r *http.Request) {
	var req model.DialRequest
	if err := decode(r, &req, 4096); err != nil {
		writeErr(w, err)
		return
	}
	if req.Agent == "" {
		writeErr(w, badRequest("agent is required"))
		return
	}
	out, err := s.Engine.StartDial(r.Context(), r.PathValue("id"), req.Agent)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, out)
}

func (s *Server) fakePush(w http.ResponseWriter, r *http.Request) {
	if s.Fake == nil {
		writeErr(w, &call.Error{Status: 404, Code: "not_found", Message: "fake push is only available with apns.driver=fake"})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, errors.New("streaming unsupported"))
		return
	}
	ch, cancel := s.Fake.Subscribe(r.PathValue("id"))
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	fmt.Fprint(w, ": subscribed\n\n")
	fl.Flush()
	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	for {
		select {
		case body := <-ch:
			fmt.Fprintf(w, "event: push\ndata: %s\n\n", body)
			fl.Flush()
		case <-keep.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// ---- media ----

func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	callID := r.PathValue("id")
	tok, err := auth.ParseCallToken(s.Config.ServerSecret, r.URL.Query().Get("token"), time.Now())
	if err != nil || tok.CallID != callID {
		writeErr(w, &call.Error{Status: 401, Code: "unauthorized", Message: "bad call token"})
		return
	}
	c, err := s.Store.GetCall(r.Context(), callID)
	if err != nil || c.DeviceID != tok.DeviceID {
		writeErr(w, &call.Error{Status: 404, Code: "not_found", Message: "call not found"})
		return
	}
	sess := s.Engine.Session(callID)
	if sess == nil || c.Status == model.StatusEnded {
		writeErr(w, &call.Error{Status: 409, Code: "call_ended", Message: "the call has ended"})
		return
	}
	_ = s.Store.TouchDevice(r.Context(), c.DeviceID, time.Now())
	s.Hub.ServeWS(w, r, sess)
}

// ---- mcp ----

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	s.MCP(&Backend{s: s, key: keyName(r)}).ServeHTTP(w, r)
}

// Backend runs MCP tools in-process with the caller's API key, through the
// same code paths as the REST handlers.
type Backend struct {
	s   *Server
	key string
}

func (b *Backend) StartCall(ctx context.Context, req model.CallRequest, wait bool, waitS int) (*model.CallOutcome, error) {
	out, _, err := b.s.startCall(ctx, b.key, req, wait, waitS)
	return out, err
}

func (b *Backend) Turn(ctx context.Context, callID string, t model.Turn, async bool, waitS int) (*model.TurnOutcome, error) {
	out, _, err := b.s.submitTurn(ctx, callID, t, async, waitS)
	return out, err
}

func (b *Backend) Hangup(ctx context.Context, callID string, say *model.Say) (*model.CallOutcome, error) {
	return b.s.doHangup(ctx, callID, say)
}

func (b *Backend) GetCall(ctx context.Context, callID string) (*model.Call, error) {
	return b.s.Engine.GetCall(ctx, callID)
}

// ---- pairing brute-force guard ----

type pairLimiter struct {
	mu    sync.Mutex
	fails []time.Time
}

const (
	pairFailWindow = 10 * time.Minute
	pairFailMax    = 20
)

func (p *pairLimiter) prune(now time.Time) {
	i := 0
	for i < len(p.fails) && now.Sub(p.fails[i]) > pairFailWindow {
		i++
	}
	p.fails = p.fails[i:]
}

func (p *pairLimiter) allow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	return len(p.fails) < pairFailMax
}

func (p *pairLimiter) fail() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fails = append(p.fails, time.Now())
}
