package media

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Transport is one live connection to the phone.
type Transport interface {
	ID() uint64
	SendJSON(ctx context.Context, m Msg) error
	SendAudio(ctx context.Context, pcm []byte) error
	Close(reason string)
}

// Inbound is one thing that happened on a connection: a control message, an
// audio frame, or the connection closing.
type Inbound struct {
	Conn   Transport
	Msg    *Msg
	Audio  []byte
	Closed bool
}

// Session is the per-call mailbox. It outlives connections so the phone can
// reconnect. The call engine is its only reader.
type Session struct {
	CallID string
	in     chan Inbound
	log    *slog.Logger

	mu     sync.Mutex
	active Transport
	conns  map[uint64]Transport
	closed bool
}

// Inbound returns the event stream. Audio frames are dropped (and counted)
// if the reader falls more than ~5 s behind.
func (s *Session) Inbound() <-chan Inbound { return s.in }

// SetActive makes t the connection Send/SendAudio write to.
func (s *Session) SetActive(t Transport) {
	s.mu.Lock()
	s.active = t
	s.mu.Unlock()
}

// Active returns the current connection or nil.
func (s *Session) Active() Transport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

var ErrNoConn = errors.New("media: no connection")

func (s *Session) Send(ctx context.Context, m Msg) error {
	t := s.Active()
	if t == nil {
		return ErrNoConn
	}
	return t.SendJSON(ctx, m)
}

func (s *Session) SendAudio(ctx context.Context, pcm []byte) error {
	t := s.Active()
	if t == nil {
		return ErrNoConn
	}
	return t.SendAudio(ctx, pcm)
}

// Connections returns how many sockets are open for the call.
func (s *Session) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

func (s *Session) deliver(ev Inbound) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	if ev.Audio != nil {
		select {
		case s.in <- ev:
		default:
			s.log.Warn("media inbound full, dropping audio frame", "call_id", s.CallID)
		}
		return
	}
	// Control messages must not be lost; block briefly.
	select {
	case s.in <- ev:
	case <-time.After(2 * time.Second):
		s.log.Error("media inbound blocked, dropping control event", "call_id", s.CallID)
	}
}

// Hub maps call ids to sessions.
type Hub struct {
	log      *slog.Logger
	mu       sync.Mutex
	sessions map[string]*Session
	nextID   atomic.Uint64

	PingEvery time.Duration // default 10 s
	DeadAfter time.Duration // default 30 s
}

func NewHub(log *slog.Logger) *Hub {
	return &Hub{log: log, sessions: map[string]*Session{}, PingEvery: 10 * time.Second, DeadAfter: 30 * time.Second}
}

// Open creates the session for a call before its push goes out.
func (h *Hub) Open(callID string) *Session {
	s := &Session{CallID: callID, in: make(chan Inbound, 256), log: h.log, conns: map[uint64]Transport{}}
	h.mu.Lock()
	h.sessions[callID] = s
	h.mu.Unlock()
	return s
}

// Close drops the session and closes its sockets.
func (h *Hub) Close(callID, reason string) {
	h.mu.Lock()
	s := h.sessions[callID]
	delete(h.sessions, callID)
	h.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	conns := make([]Transport, 0, len(s.conns))
	for _, c := range s.conns {
		conns = append(conns, c)
	}
	s.active = nil
	s.mu.Unlock()
	for _, c := range conns {
		c.Close(reason)
	}
}

func (h *Hub) Get(callID string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[callID]
}

// ServeWS upgrades the request and pumps the socket into the call's session.
// The caller has already checked the token. It returns when the socket closes.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request, s *Session) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // phones send no Origin
	if err != nil {
		h.log.Warn("ws accept failed", "call_id", s.CallID, "err", err)
		return
	}
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t := &wsTransport{id: h.nextID.Add(1), c: c, ctx: ctx}
	t.lastRx.Store(time.Now().UnixNano())

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		c.Close(websocket.StatusNormalClosure, "call ended")
		return
	}
	s.conns[t.id] = t
	s.mu.Unlock()
	h.log.Info("ws connected", "call_id", s.CallID, "conn", t.id, "remote", r.RemoteAddr)

	go h.keepalive(ctx, t, cancel)

	defer func() {
		s.mu.Lock()
		delete(s.conns, t.id)
		if s.active == t {
			s.active = nil
		}
		s.mu.Unlock()
		t.Close("bye")
		s.deliver(Inbound{Conn: t, Closed: true})
		h.log.Info("ws closed", "call_id", s.CallID, "conn", t.id)
	}()

	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		t.lastRx.Store(time.Now().UnixNano())
		if typ == websocket.MessageBinary {
			s.deliver(Inbound{Conn: t, Audio: data})
			continue
		}
		m, err := Decode(data)
		if err != nil {
			h.log.Warn("ws bad json", "call_id", s.CallID, "err", err)
			continue
		}
		switch m.Type {
		case TypePing:
			_ = t.SendJSON(ctx, Msg{Type: TypePong})
		case TypePong:
		case TypeLog:
			h.log.Info("app log", "call_id", s.CallID, "level", m.Level, "msg", m.Text)
		default:
			mm := m
			s.deliver(Inbound{Conn: t, Msg: &mm})
		}
	}
}

func (h *Hub) keepalive(ctx context.Context, t *wsTransport, cancel context.CancelFunc) {
	tick := time.NewTicker(h.PingEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if time.Since(time.Unix(0, t.lastRx.Load())) > h.DeadAfter {
				h.log.Warn("ws silent too long, closing", "conn", t.id)
				t.Close("timeout")
				cancel()
				return
			}
			_ = t.SendJSON(ctx, Msg{Type: TypePing})
		}
	}
}

type wsTransport struct {
	id     uint64
	c      *websocket.Conn
	ctx    context.Context
	wmu    sync.Mutex
	lastRx atomic.Int64
	once   sync.Once
}

func (t *wsTransport) ID() uint64 { return t.id }

func (t *wsTransport) SendJSON(ctx context.Context, m Msg) error {
	return t.write(ctx, websocket.MessageText, m.Encode())
}

func (t *wsTransport) SendAudio(ctx context.Context, pcm []byte) error {
	return t.write(ctx, websocket.MessageBinary, pcm)
}

func (t *wsTransport) write(ctx context.Context, typ websocket.MessageType, b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return t.c.Write(wctx, typ, b)
}

// Close starts the close handshake without blocking the caller (the library
// waits up to 5 s for the peer's close frame).
func (t *wsTransport) Close(reason string) {
	t.once.Do(func() { go t.c.Close(websocket.StatusNormalClosure, reason) })
}
