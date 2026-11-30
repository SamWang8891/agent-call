// Package media carries call audio and control messages between the server
// and the phone (api/media-protocol.md). The call engine only sees Session;
// the WebSocket details stay here behind the Transport interface so a v2
// WebRTC transport can be added later.
package media

import "encoding/json"

// Message types (api/media-protocol.md).
const (
	// app → server
	TypeHello        = "hello"
	TypeAnswered     = "answered"
	TypeDeclined     = "declined"
	TypeEnded        = "ended"
	TypePlaybackDone = "playback_done"
	TypeDTMF         = "dtmf"
	TypeMuted        = "muted"
	TypeLog          = "log"
	// server → app
	TypeRingCancel    = "ring_cancel"
	TypePlayStart     = "play_start"
	TypePlayEnd       = "play_end"
	TypeListen        = "listen"
	TypeStopListening = "stop_listening"
	TypeEarcon        = "earcon"
	TypeEarconStop    = "earcon_stop"
	TypeHangup        = "hangup"
	// both
	TypePing = "ping"
	TypePong = "pong"
)

// App states in hello.
const (
	StateRinging = "ringing"
	StateActive  = "active"
)

// Earcon names bundled in the app.
const (
	EarconListenBeep = "listen_beep"
	EarconProcessing = "processing_loop"
	EarconDone       = "done"
	EarconError      = "error"
)

// Audio formats.
const (
	UplinkRate       = 16000
	UplinkFrameBytes = 640 // 20 ms
	DownlinkRate     = 24000
	DownlinkMaxFrame = 4800 // 100 ms
)

// Msg is the flat union of every control message. Unused fields are omitted.
type Msg struct {
	Type       string `json:"type"`
	CallID     string `json:"call_id,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	State      string `json:"state,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Seq        int    `json:"seq,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Cue        string `json:"cue,omitempty"`
	MaxSeconds int    `json:"max_seconds,omitempty"`
	Name       string `json:"name,omitempty"`
	Loop       bool   `json:"loop,omitempty"`
	Digits     string `json:"digits,omitempty"`
	On         *bool  `json:"on,omitempty"`
	Level      string `json:"level,omitempty"`
	Text       string `json:"msg,omitempty"`
}

func (m Msg) Encode() []byte {
	b, _ := json.Marshal(m)
	return b
}

func Decode(b []byte) (Msg, error) {
	var m Msg
	err := json.Unmarshal(b, &m)
	return m, err
}
