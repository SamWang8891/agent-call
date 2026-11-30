// Package model holds the JSON types of the public API (api/openapi.yaml).
// The server, the Go client, the CLI and the MCP server all use these.
package model

import (
	"encoding/json"
	"errors"
	"time"
)

const (
	ModeAnnounce = "announce"
	ModeVoice    = "voice"
	ModeText     = "text"
	ModeConverse = "converse"
	ModeCallback = "callback" // a callback session (the user calls back missed calls)
	ModeInbound  = "inbound"  // the user called an agent

	PriorityNormal = "normal"
	PriorityUrgent = "urgent"
)

// Call statuses. Active sub-states are reported in Call.Status too.
const (
	StatusCreated       = "created"
	StatusPushing       = "pushing"
	StatusRinging       = "ringing"
	StatusAnswered      = "answered"
	StatusActive        = "active"
	StatusPlaying       = "playing"
	StatusListening     = "listening"
	StatusProcessing    = "processing"
	StatusWaitingCaller = "waiting_caller"
	StatusRetryWait     = "retry_wait"
	StatusEscalating    = "escalating"
	StatusEnded         = "ended"
)

// End reasons.
const (
	EndCompleted     = "completed"
	EndHangupUser    = "hangup_user"
	EndHangupCaller  = "hangup_caller"
	EndDeclined      = "declined"
	EndMissed        = "missed"
	EndPushFailed    = "push_failed"
	EndCallerTimeout = "caller_timeout"
	EndError         = "error"
)

// Turn result kinds.
const (
	KindSpeech   = "speech"
	KindNoSpeech = "no_speech"
	KindDTMF     = "dtmf"
	KindHangup   = "hangup"
	KindNone     = "none"
)

type Say struct {
	Text        string `json:"text,omitempty"`
	Voice       string `json:"voice,omitempty"`
	TTS         string `json:"tts,omitempty"`
	AudioURL    string `json:"audio_url,omitempty"`
	AudioBase64 string `json:"audio_base64,omitempty"`
	Format      string `json:"format,omitempty"`
}

func (s *Say) Validate() error {
	if s == nil {
		return nil
	}
	n := 0
	for _, v := range []string{s.Text, s.AudioURL, s.AudioBase64} {
		if v != "" {
			n++
		}
	}
	if n != 1 {
		return errors.New("say needs exactly one of text, audio_url, audio_base64")
	}
	if len([]rune(s.Text)) > 2000 {
		return errors.New("say.text is longer than 2000 characters")
	}
	return nil
}

type Listen struct {
	Return           []string `json:"return,omitempty"`
	STT              string   `json:"stt,omitempty"`
	Language         string   `json:"language,omitempty"`
	Prompt           string   `json:"prompt,omitempty"`
	MaxSeconds       int      `json:"max_seconds,omitempty"`
	SilenceMs        int      `json:"silence_ms,omitempty"`
	NoSpeechTimeoutS int      `json:"no_speech_timeout_s,omitempty"`
	// Reprompt: absent = config default, JSON null = no reprompt, object = Say.
	Reprompt json.RawMessage `json:"reprompt,omitempty"`
}

// RepromptSay resolves Reprompt against the config default text.
func (l *Listen) RepromptSay(defaultText string) (*Say, error) {
	if l == nil || len(l.Reprompt) == 0 {
		if defaultText == "" {
			return nil, nil
		}
		return &Say{Text: defaultText}, nil
	}
	if string(l.Reprompt) == "null" {
		return nil, nil
	}
	var s Say
	if err := json.Unmarshal(l.Reprompt, &s); err != nil {
		return nil, errors.New("listen.reprompt must be null or a say object")
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

func (l *Listen) Validate() error {
	if l == nil {
		return nil
	}
	for _, r := range l.Return {
		if r != "text" && r != "audio" {
			return errors.New("listen.return items must be text or audio")
		}
	}
	if l.MaxSeconds < 0 || l.MaxSeconds > 300 {
		return errors.New("listen.max_seconds must be 1..300")
	}
	if l.SilenceMs != 0 && (l.SilenceMs < 200 || l.SilenceMs > 5000) {
		return errors.New("listen.silence_ms must be 200..5000")
	}
	if l.NoSpeechTimeoutS < 0 || l.NoSpeechTimeoutS > 60 {
		return errors.New("listen.no_speech_timeout_s must be 1..60")
	}
	_, err := l.RepromptSay("")
	return err
}

// Wants reports whether the listen asks for a return kind.
func (l *Listen) Wants(kind string) bool {
	if l == nil {
		return false
	}
	for _, r := range l.Return {
		if r == kind {
			return true
		}
	}
	return false
}

type Turn struct {
	Say    *Say    `json:"say,omitempty"`
	Listen *Listen `json:"listen,omitempty"`
}

func (t *Turn) Validate() error {
	if t.Say == nil && t.Listen == nil {
		return errors.New("a turn needs say, listen or both")
	}
	if err := t.Say.Validate(); err != nil {
		return err
	}
	return t.Listen.Validate()
}

type TurnResult struct {
	Kind         string  `json:"kind"`
	Text         *string `json:"text"`
	Language     *string `json:"language"`
	AudioURL     *string `json:"audio_url"`
	RecordingID  *string `json:"recording_id"`
	DurationMs   int     `json:"duration_ms"`
	DTMF         *string `json:"dtmf"`
	STTProvider  *string `json:"stt_provider"`
	STTLatencyMs *int    `json:"stt_latency_ms"`
	Error        string  `json:"error,omitempty"`
}

type TurnOutcome struct {
	CallID    string      `json:"call_id"`
	Turn      int         `json:"turn"`
	Result    *TurnResult `json:"result"`
	CallState string      `json:"call_state"`
}

type CallOutcome struct {
	TurnOutcome
	Status    string         `json:"status"`
	EndReason *string        `json:"end_reason"`
	Attempts  int            `json:"attempts"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type RingOptions struct {
	TimeoutS       *int  `json:"timeout_s,omitempty"`
	Retries        *int  `json:"retries,omitempty"`
	RetryGapS      *int  `json:"retry_gap_s,omitempty"`
	RetryOnDecline *bool `json:"retry_on_decline,omitempty"`
}

type CallRequest struct {
	Device         string         `json:"device,omitempty"`
	CallerName     string         `json:"caller_name,omitempty"`
	Mode           string         `json:"mode,omitempty"`
	Priority       string         `json:"priority,omitempty"`
	Say            *Say           `json:"say,omitempty"`
	Listen         *Listen        `json:"listen,omitempty"`
	Ack            bool           `json:"ack,omitempty"`
	Repeat         *int           `json:"repeat,omitempty"`
	Goodbye        *Say           `json:"goodbye,omitempty"`
	Ring           *RingOptions   `json:"ring,omitempty"`
	CallerTimeoutS int            `json:"caller_timeout_s,omitempty"`
	Webhook        string         `json:"webhook,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	// CallbackIntro overrides callback.intro when this call is played back in
	// a callback (placeholders as in the config).
	CallbackIntro string `json:"callback_intro,omitempty"`
}

type TurnRecord struct {
	Turn      int         `json:"turn"`
	Say       *Say        `json:"say,omitempty"`
	Listen    *Listen     `json:"listen"`
	Result    *TurnResult `json:"result"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
}

type Call struct {
	CallID     string         `json:"call_id"`
	DeviceID   string         `json:"device_id"`
	DeviceName string         `json:"device_name,omitempty"`
	APIKeyName string         `json:"api_key_name,omitempty"`
	CallerName string         `json:"caller_name,omitempty"`
	Mode       string         `json:"mode"`
	Priority   string         `json:"priority"`
	Status     string         `json:"status"`
	EndReason  *string        `json:"end_reason"`
	Attempts   int            `json:"attempts"`
	CreatedAt  time.Time      `json:"created_at"`
	AnsweredAt *time.Time     `json:"answered_at"`
	EndedAt    *time.Time     `json:"ended_at"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	// CalledBackAt is when the user heard this missed call in a callback.
	CalledBackAt   *time.Time   `json:"called_back_at"`
	CallbackResult *TurnResult  `json:"callback_result"`
	Turns          []TurnRecord `json:"turns"`
}

type Device struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Platform    string     `json:"platform"`
	APNsEnv     string     `json:"apns_env,omitempty"`
	TokenPrefix *string    `json:"token_prefix"`
	AppVersion  *string    `json:"app_version"`
	CreatedAt   time.Time  `json:"created_at"`
	LastSeenAt  *time.Time `json:"last_seen_at"`
	Busy        bool       `json:"busy"`
}

type DeviceList struct {
	Devices []Device `json:"devices"`
}

type PairCodeRequest struct {
	Name string `json:"name"`
}

type PairCodeResponse struct {
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expires_at"`
	PairURL   string    `json:"pair_url"`
}

type PairRequest struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	Platform   string `json:"platform,omitempty"`
	VoIPToken  string `json:"voip_token"`
	APNsEnv    string `json:"apns_env"`
	AppVersion string `json:"app_version,omitempty"`
}

type PairResponse struct {
	DeviceID     string `json:"device_id"`
	DeviceSecret string `json:"device_secret"`
	Name         string `json:"name"`
}

type TokenUpdate struct {
	VoIPToken  string `json:"voip_token"`
	APNsEnv    string `json:"apns_env,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
}

type TestCallRequest struct {
	DelayS *int   `json:"delay_s,omitempty"`
	Mode   string `json:"mode,omitempty"`
}

type TestCallResponse struct {
	CallID string    `json:"call_id"`
	RingAt time.Time `json:"ring_at"`
}

type CallbackResponse struct {
	CallID    string `json:"call_id"`
	WSURL     string `json:"ws_url"`
	CallToken string `json:"call_token"`
	Missed    int    `json:"missed"`
}

type DialRequest struct {
	Agent string `json:"agent"`
}

type DialResponse struct {
	CallID    string `json:"call_id"`
	WSURL     string `json:"ws_url"`
	CallToken string `json:"call_token"`
	Agent     string `json:"agent"`
}

type AgentInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type AgentList struct {
	Agents []AgentInfo `json:"agents"`
}

type HangupRequest struct {
	Say *Say `json:"say,omitempty"`
}

// Event is an SSE data object / webhook body. Fields holds the
// event-specific keys, flattened next to the common ones when marshaled.
type Event struct {
	Event    string         `json:"event"`
	CallID   string         `json:"call_id"`
	TS       time.Time      `json:"ts"`
	Attempt  int            `json:"attempt"`
	Metadata map[string]any `json:"metadata,omitempty"`
	Fields   map[string]any `json:"-"`
}

func (e Event) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(e.Fields)+5)
	for k, v := range e.Fields {
		m[k] = v
	}
	m["event"] = e.Event
	m["call_id"] = e.CallID
	m["ts"] = e.TS.UTC().Format(time.RFC3339Nano)
	m["attempt"] = e.Attempt
	if len(e.Metadata) > 0 {
		m["metadata"] = e.Metadata
	}
	return json.Marshal(m)
}

func (e *Event) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	e.Fields = map[string]any{}
	for k, raw := range m {
		var err error
		switch k {
		case "event":
			err = json.Unmarshal(raw, &e.Event)
		case "call_id":
			err = json.Unmarshal(raw, &e.CallID)
		case "ts":
			err = json.Unmarshal(raw, &e.TS)
		case "attempt":
			err = json.Unmarshal(raw, &e.Attempt)
		case "metadata":
			err = json.Unmarshal(raw, &e.Metadata)
		default:
			var v any
			err = json.Unmarshal(raw, &v)
			e.Fields[k] = v
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Event names.
const (
	EvPushing       = "call.pushing"
	EvRinging       = "call.ringing"
	EvAnswered      = "call.answered"
	EvDeclined      = "call.declined"
	EvRetrying      = "call.retrying"
	EvEscalated     = "call.escalated"
	EvMissed        = "call.missed"
	EvEnded         = "call.ended"
	EvWaitingCaller = "call.waiting_caller"
	EvPlaying       = "turn.playing"
	EvListening     = "turn.listening"
	EvSpeechStarted = "turn.speech_started"
	EvSpeechEnded   = "turn.speech_ended"
	EvProcessing    = "turn.processing"
	EvResult        = "turn.result"
	EvCallback      = "call.callback" // on the original missed call
)

type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func Ptr[T any](v T) *T { return &v }
