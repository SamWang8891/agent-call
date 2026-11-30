// Package config loads and validates the agentcall YAML config.
//
// Secrets never live in the YAML: every *_env field names an environment
// variable, and the APNs key is a mounted file.
package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen          string `yaml:"listen"`
	PublicBaseURL   string `yaml:"public_base_url"`
	ServerSecretEnv string `yaml:"server_secret_env"`
	DefaultDevice   string `yaml:"default_device"`
	FFmpegPath      string `yaml:"ffmpeg_path"`

	APIKeys        []APIKey       `yaml:"api_keys"`
	APNs           APNs           `yaml:"apns"`
	Call           CallDefaults   `yaml:"call"`
	Ring           Ring           `yaml:"ring"`
	Converse       Converse       `yaml:"converse"`
	ListenDefaults ListenDefaults `yaml:"listen_defaults"`
	STT            STT            `yaml:"stt"`
	TTS            TTS            `yaml:"tts"`
	Escalation     Escalation     `yaml:"escalation"`
	Policy         Policy         `yaml:"policy"`
	Storage        Storage        `yaml:"storage"`
	Messages       Messages       `yaml:"messages"`
	Callback       Callback       `yaml:"callback"`
	Agents         []Agent        `yaml:"agents"`
	AgentDefaults  AgentDefaults  `yaml:"agent_defaults"`

	// ServerSecret is resolved from ServerSecretEnv by Load.
	ServerSecret []byte `yaml:"-"`
}

type APIKey struct {
	Name   string `yaml:"name"`
	SHA256 string `yaml:"sha256"`
}

type APNs struct {
	Driver      string `yaml:"driver"` // real | log | fake
	TeamID      string `yaml:"team_id"`
	KeyID       string `yaml:"key_id"`
	KeyPath     string `yaml:"key_path"`
	BundleID    string `yaml:"bundle_id"`
	AckTimeoutS int    `yaml:"ack_timeout_s"`
}

// CallDefaults are applied when a call request leaves a field out.
type CallDefaults struct {
	CallerName string `yaml:"caller_name"`
	Handle     string `yaml:"handle"`
	HandleType string `yaml:"handle_type"` // generic | phone | email
}

type Ring struct {
	TimeoutS       int  `yaml:"timeout_s"`
	Retries        int  `yaml:"retries"`
	RetryGapS      int  `yaml:"retry_gap_s"`
	RetryOnDecline bool `yaml:"retry_on_decline"`
}

type Converse struct {
	CallerTimeoutS int    `yaml:"caller_timeout_s"`
	TimeoutMessage string `yaml:"timeout_message"`
}

type ListenDefaults struct {
	Return           []string `yaml:"return"`
	MaxSeconds       int      `yaml:"max_seconds"`
	SilenceMs        int      `yaml:"silence_ms"`
	NoSpeechTimeoutS int      `yaml:"no_speech_timeout_s"`
	Reprompt         string   `yaml:"reprompt"` // "" disables the default reprompt
}

type Provider struct {
	BaseURL   string `yaml:"base_url"`
	Model     string `yaml:"model"`
	Voice     string `yaml:"voice"`
	APIKey    string `yaml:"api_key"`
	APIKeyEnv string `yaml:"api_key_env"`
	TimeoutS  int    `yaml:"timeout_s"`
	Format    string `yaml:"format"` // TTS: "wav" to ask for WAV instead of raw PCM
}

// ResolvedAPIKey returns the inline key or the one from APIKeyEnv.
func (p Provider) ResolvedAPIKey() string {
	if p.APIKeyEnv != "" {
		if v := os.Getenv(p.APIKeyEnv); v != "" {
			return v
		}
	}
	return p.APIKey
}

func (p Provider) Timeout() time.Duration {
	if p.TimeoutS <= 0 {
		return 60 * time.Second
	}
	return time.Duration(p.TimeoutS) * time.Second
}

type STT struct {
	Default                string              `yaml:"default"`
	Providers              map[string]Provider `yaml:"providers"`
	Language               string              `yaml:"language"`
	Prompt                 string              `yaml:"prompt"`
	OpenCC                 string              `yaml:"opencc"`
	MinSpeechMs            int                 `yaml:"min_speech_ms"`
	HallucinationBlocklist []string            `yaml:"hallucination_blocklist"`
}

type TTS struct {
	Default   string              `yaml:"default"`
	Providers map[string]Provider `yaml:"providers"`
}

type Escalation struct {
	AlarmKit bool `yaml:"alarmkit"`
	Bark     Bark `yaml:"bark"`
}

type Bark struct {
	Enabled bool   `yaml:"enabled"`
	URLEnv  string `yaml:"url_env"`
	Level   string `yaml:"level"`
	Title   string `yaml:"title"`
}

type QuietHours struct {
	Start string `yaml:"start"` // "HH:MM"
	End   string `yaml:"end"`
	TZ    string `yaml:"tz"`
}

type Policy struct {
	QuietHours       *QuietHours `yaml:"quiet_hours"`
	DuringQuietHours string      `yaml:"during_quiet_hours"` // urgent_only | allow | deny
	MaxCallsPerHour  int         `yaml:"max_calls_per_hour"`
}

type Storage struct {
	SQLite        string `yaml:"sqlite"`
	RecordingsDir string `yaml:"recordings_dir"`
	TTSCacheDir   string `yaml:"tts_cache_dir"`
	RetentionDays int    `yaml:"retention_days"`
}

// Agent is someone the user can call from the phone (「打給 Hermes」).
type Agent struct {
	ID        string `yaml:"id"`   // lowercase, used in the API
	Name      string `yaml:"name"` // shown in the app, Recents and Siri
	Kind      string `yaml:"kind"` // openai_chat | webhook
	BaseURL   string `yaml:"base_url"`
	URL       string `yaml:"url"` // webhook
	Model     string `yaml:"model"`
	APIKey    string `yaml:"api_key"`
	APIKeyEnv string `yaml:"api_key_env"`
	// Empty fields fall back to agent_defaults.
	SystemPrompt   string   `yaml:"system_prompt"`
	Greeting       string   `yaml:"greeting"`
	Thinking       string   `yaml:"thinking"`
	ThinkingAfterS int      `yaml:"thinking_after_s"`
	TimeoutS       int      `yaml:"timeout_s"`
	GoodbyePhrases []string `yaml:"goodbye_phrases"`
	Farewell       string   `yaml:"farewell"`
	TTS            string   `yaml:"tts"`
	Voice          string   `yaml:"voice"`
	SilenceMs      int      `yaml:"silence_ms"`
	MaxCallMinutes int      `yaml:"max_call_minutes"`
}

// ResolvedAPIKey returns the inline key or the one from APIKeyEnv.
func (a Agent) ResolvedAPIKey() string {
	if a.APIKeyEnv != "" {
		if v := os.Getenv(a.APIKeyEnv); v != "" {
			return v
		}
	}
	return a.APIKey
}

// AgentDefaults fill the empty fields of every agent. Texts may use {name}.
type AgentDefaults struct {
	SystemPrompt   string   `yaml:"system_prompt"`
	Greeting       string   `yaml:"greeting"`
	Thinking       string   `yaml:"thinking"`         // said when the agent is slow ("" = only the processing sound)
	ThinkingAfterS int      `yaml:"thinking_after_s"` // when to say Thinking
	TimeoutS       int      `yaml:"timeout_s"`        // give up on one answer
	TimeoutMessage string   `yaml:"timeout_message"`  // said when an answer times out or fails
	NoSpeech       string   `yaml:"no_speech"`        // said once when the user is silent
	GoodbyePhrases []string `yaml:"goodbye_phrases"`  // a short utterance with one of these ends the call
	Farewell       string   `yaml:"farewell"`
	SilenceMs      int      `yaml:"silence_ms"`
	MaxCallMinutes int      `yaml:"max_call_minutes"`
}

// Callback configures 「回撥未接來電」: which missed calls are played back and
// the sentences around them. Every text is a template; placeholders:
// {caller} {when} {month} {day} {weekday} {period} {time} {h12} {h24} {hh}
// {m} {mm} {hhmm} {ago}. {when} is when_today / when_yesterday / when_older.
type Callback struct {
	WindowHours   int      `yaml:"window_hours"` // missed calls older than this are not played
	MaxCalls      int      `yaml:"max_calls"`
	Timezone      string   `yaml:"timezone"` // for {when}/{time}; "" = server local time
	Intro         string   `yaml:"intro"`    // said before each missed call
	WhenToday     string   `yaml:"when_today"`
	WhenYesterday string   `yaml:"when_yesterday"`
	WhenOlder     string   `yaml:"when_older"`
	Time          string   `yaml:"time"`         // {time}, e.g. "{h12}點{m}分"
	TimeOnHour    string   `yaml:"time_on_hour"` // {time} when the minute is 0, e.g. "{h12}點整"
	Weekdays      []string `yaml:"weekdays"`     // Sunday first
	None          string   `yaml:"none"`         // no missed calls
	Outro         string   `yaml:"outro"`        // after the last one ("" = nothing)
	Periods       []Period `yaml:"periods"`      // {period} by start time, ascending
}

// Period names part of the day from From ("HH:MM") until the next period.
type Period struct {
	From string `yaml:"from"`
	Name string `yaml:"name"`
}

// Messages holds every sentence agentcall itself says or shows. Callers'
// sentences come from their requests.
type Messages struct {
	TestCall      string `yaml:"test_call"`
	TestCallName  string `yaml:"test_call_caller_name"`
	AckConfirmed  string `yaml:"ack_confirmed"`   // "" = only the done earcon
	ServerError   string `yaml:"server_error"`    // said before hanging up on an internal error
	Unconfirmed   string `yaml:"ack_unconfirmed"` // "" = say nothing when ack never came
	CallerHangup  string `yaml:"caller_hangup"`   // unused unless set
	BarkTitle     string `yaml:"bark_title"`
	BarkBody      string `yaml:"bark_body"`
	PairQRCaption string `yaml:"pair_qr_caption"`
}

// Default returns a config with every default filled in.
func Default() *Config {
	return &Config{
		Listen:          ":8080",
		PublicBaseURL:   "http://localhost:8080",
		ServerSecretEnv: "AGENTCALL_SERVER_SECRET",
		APNs: APNs{
			Driver:      "log",
			AckTimeoutS: 10,
		},
		Call: CallDefaults{CallerName: "Agent Call", Handle: "agentcall", HandleType: "generic"},
		Ring: Ring{TimeoutS: 45, Retries: 2, RetryGapS: 90},
		Converse: Converse{
			CallerTimeoutS: 90,
			TimeoutMessage: "我晚點再打給你。",
		},
		ListenDefaults: ListenDefaults{
			Return:           []string{"text"},
			MaxSeconds:       30,
			SilenceMs:        700, // plan said 900; 700 feels quicker on real calls (D42)
			NoSpeechTimeoutS: 8,
			Reprompt:         "我沒聽到，請再說一次。",
		},
		STT: STT{
			Default:     "local",
			Language:    "zh",
			Prompt:      "以下是繁體中文的對話。",
			OpenCC:      "s2twp",
			MinSpeechMs: 300,
		},
		TTS: TTS{Default: "local"},
		Escalation: Escalation{
			AlarmKit: true, // M0: works from the push handler, rings in silent mode + Sleep (docs/spike-results.md)
			Bark:     Bark{URLEnv: "BARK_URL", Level: "critical"},
		},
		Policy: Policy{DuringQuietHours: "urgent_only", MaxCallsPerHour: 6},
		Storage: Storage{
			SQLite:        "./data/agentcall.db",
			RecordingsDir: "./data/recordings",
			TTSCacheDir:   "./data/tts-cache",
			RetentionDays: 7,
		},
		AgentDefaults: AgentDefaults{
			SystemPrompt: "你正在透過電話跟使用者講話，你說的每個字都會被念出來。使用者的話來自語音辨識，可能有錯字或同音字，請照意思理解。" +
				"用繁體中文、口語、一到三句話回答；不要用 markdown、清單、網址、程式碼或表情符號，數字和時間用念得出來的方式寫。" +
				"需要花時間的工作先說一句你要做什麼。對話該結束時（例如使用者道別），在回答最後加上 [[hangup]]。",
			Greeting:       "你好，我是{name}，請說。",
			Thinking:       "我還在處理，請稍等一下。",
			ThinkingAfterS: 12,
			TimeoutS:       120,
			TimeoutMessage: "抱歉，{name}現在沒有回應，你可以再說一次。",
			NoSpeech:       "我沒聽到，請再說一次。",
			GoodbyePhrases: []string{"再見", "掰掰", "拜拜", "沒事了", "先這樣", "bye"},
			Farewell:       "好，再見。",
			SilenceMs:      1000,
			MaxCallMinutes: 30,
		},
		Callback: Callback{
			WindowHours:   24,
			MaxCalls:      5,
			Timezone:      "Asia/Taipei",
			Intro:         "這是{when}，{caller}打來的電話：",
			WhenToday:     "今天{period}{time}",
			WhenYesterday: "昨天{period}{time}",
			WhenOlder:     "{month}月{day}日{period}{time}",
			Time:          "{h12}點{m}分",
			TimeOnHour:    "{h12}點整",
			Weekdays:      []string{"星期日", "星期一", "星期二", "星期三", "星期四", "星期五", "星期六"},
			None:          "目前沒有未接來電。",
			Outro:         "以上是全部的未接來電。",
			Periods: []Period{
				{From: "00:00", Name: "凌晨"}, {From: "05:00", Name: "早上"}, {From: "11:00", Name: "中午"},
				{From: "13:00", Name: "下午"}, {From: "18:00", Name: "晚上"},
			},
		},
		Messages: Messages{
			TestCall:      "這是 Agent Call 的測試來電。聽到這句話就代表一切正常。",
			TestCallName:  "Agent Call 測試",
			ServerError:   "抱歉，系統發生錯誤，先掛斷了。",
			BarkTitle:     "Agent Call 來電沒有接",
			BarkBody:      "{caller}：{message}",
			PairQRCaption: "用 iPhone 相機掃描這個 QR code 完成配對（10 分鐘內有效）",
		},
	}
}

// Load reads path (YAML) over the defaults, resolves secrets and validates.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	if err := cfg.resolveSecrets(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) resolveSecrets() error {
	if c.ServerSecretEnv != "" {
		if v := os.Getenv(c.ServerSecretEnv); v != "" {
			c.ServerSecret = []byte(v)
		}
	}
	return nil
}

var (
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hhmm      = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
	agentID   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// Validate checks values that would make calls misbehave.
func (c *Config) Validate() error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }

	if c.PublicBaseURL == "" {
		add("public_base_url is required")
	}
	switch c.APNs.Driver {
	case "real":
		if c.APNs.TeamID == "" || c.APNs.KeyID == "" || c.APNs.KeyPath == "" || c.APNs.BundleID == "" {
			add("apns.driver=real needs team_id, key_id, key_path and bundle_id")
		}
	case "log", "fake":
	default:
		add("apns.driver must be real, log or fake (got %q)", c.APNs.Driver)
	}
	if c.APNs.AckTimeoutS < 1 {
		add("apns.ack_timeout_s must be >= 1")
	}
	switch c.Call.HandleType {
	case "generic", "phone", "email":
	default:
		add("call.handle_type must be generic, phone or email")
	}
	if c.Ring.TimeoutS < 1 || c.Ring.TimeoutS > 55 {
		add("ring.timeout_s must be 1..55 (iOS stops ringing near 60 s)")
	}
	if c.Ring.Retries < 0 || c.Ring.Retries > 10 {
		add("ring.retries must be 0..10")
	}
	if c.Ring.RetryGapS < 1 || c.Ring.RetryGapS >= 180 {
		add("ring.retry_gap_s must be 1..179 (the iOS repeated-calls exception needs < 3 minutes)")
	}
	if c.Converse.CallerTimeoutS < 1 {
		add("converse.caller_timeout_s must be >= 1")
	}
	for _, r := range c.ListenDefaults.Return {
		if r != "text" && r != "audio" {
			add("listen_defaults.return items must be text or audio")
		}
	}
	if c.ListenDefaults.MaxSeconds < 1 || c.ListenDefaults.SilenceMs < 100 || c.ListenDefaults.NoSpeechTimeoutS < 1 {
		add("listen_defaults: max_seconds >= 1, silence_ms >= 100, no_speech_timeout_s >= 1")
	}
	seen := map[string]bool{}
	for i, k := range c.APIKeys {
		if k.Name == "" {
			add("api_keys[%d].name is required", i)
		}
		if seen[k.Name] {
			add("api_keys: duplicate name %q", k.Name)
		}
		seen[k.Name] = true
		if !hexSHA256.MatchString(strings.ToLower(k.SHA256)) {
			add("api_keys[%d].sha256 must be 64 lowercase hex chars (run: agentcall apikey new)", i)
		}
	}
	if c.STT.Default != "" && len(c.STT.Providers) > 0 {
		if _, ok := c.STT.Providers[c.STT.Default]; !ok {
			add("stt.default %q is not in stt.providers", c.STT.Default)
		}
	}
	if c.TTS.Default != "" && len(c.TTS.Providers) > 0 {
		if _, ok := c.TTS.Providers[c.TTS.Default]; !ok {
			add("tts.default %q is not in tts.providers", c.TTS.Default)
		}
	}
	switch c.Policy.DuringQuietHours {
	case "urgent_only", "allow", "deny":
	default:
		add("policy.during_quiet_hours must be urgent_only, allow or deny")
	}
	if q := c.Policy.QuietHours; q != nil {
		if !hhmm.MatchString(q.Start) || !hhmm.MatchString(q.End) {
			add("policy.quiet_hours start/end must be HH:MM")
		}
		if q.TZ != "" {
			if _, err := time.LoadLocation(q.TZ); err != nil {
				add("policy.quiet_hours.tz: %v", err)
			}
		}
	}
	if c.Callback.WindowHours < 1 || c.Callback.MaxCalls < 1 || c.Callback.MaxCalls > 20 {
		add("callback: window_hours >= 1, max_calls 1..20")
	}
	if c.Callback.Timezone != "" {
		if _, err := time.LoadLocation(c.Callback.Timezone); err != nil {
			add("callback.timezone: %v", err)
		}
	}
	if len(c.Callback.Weekdays) != 7 {
		add("callback.weekdays needs 7 names, Sunday first")
	}
	prev := -1
	for i, p := range c.Callback.Periods {
		if !hhmm.MatchString(p.From) {
			add("callback.periods[%d].from must be HH:MM", i)
			continue
		}
		m := (int(p.From[0]-'0')*10+int(p.From[1]-'0'))*60 + int(p.From[3]-'0')*10 + int(p.From[4]-'0')
		if m <= prev {
			add("callback.periods must be in ascending order")
		}
		prev = m
	}
	agentIDs := map[string]bool{}
	for i, a := range c.Agents {
		if !agentID.MatchString(a.ID) || a.Name == "" {
			add("agents[%d]: id (lowercase letters, digits, -) and name are required", i)
		}
		if agentIDs[a.ID] {
			add("agents: duplicate id %q", a.ID)
		}
		agentIDs[a.ID] = true
		switch a.Kind {
		case "openai_chat":
			if a.BaseURL == "" {
				add("agents[%d] (%s): kind openai_chat needs base_url", i, a.ID)
			}
		case "webhook":
			if a.URL == "" {
				add("agents[%d] (%s): kind webhook needs url", i, a.ID)
			}
		default:
			add("agents[%d] (%s): kind must be openai_chat or webhook", i, a.ID)
		}
	}
	if c.Storage.RetentionDays < 0 {
		add("storage.retention_days must be >= 0 (0 keeps everything)")
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}

// RequireServerSecret fails when the HMAC secret is missing or too short.
func (c *Config) RequireServerSecret() error {
	if len(c.ServerSecret) < 16 {
		return fmt.Errorf("environment variable %s must hold at least 16 bytes (try: openssl rand -hex 32)", c.ServerSecretEnv)
	}
	return nil
}

// APIKeyNameByHash maps a lowercase hex SHA-256 to the key name.
func (c *Config) APIKeyNameByHash() map[string]string {
	m := make(map[string]string, len(c.APIKeys))
	for _, k := range c.APIKeys {
		m[strings.ToLower(k.SHA256)] = k.Name
	}
	return m
}

// IsHex reports whether s is non-empty lowercase/uppercase hex.
func IsHex(s string) bool {
	if s == "" {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Agent returns the agent with this id or (case-insensitive) name, with
// agent_defaults applied and {name} filled in.
func (c *Config) Agent(ref string) (Agent, bool) {
	for _, a := range c.Agents {
		if a.ID == ref || strings.EqualFold(a.Name, ref) || strings.EqualFold(a.ID, ref) {
			d := c.AgentDefaults
			pick := func(v, def string) string {
				if v == "" {
					v = def
				}
				return strings.ReplaceAll(v, "{name}", a.Name)
			}
			a.SystemPrompt = pick(a.SystemPrompt, d.SystemPrompt)
			a.Greeting = pick(a.Greeting, d.Greeting)
			a.Thinking = pick(a.Thinking, d.Thinking)
			a.Farewell = pick(a.Farewell, d.Farewell)
			if a.ThinkingAfterS == 0 {
				a.ThinkingAfterS = d.ThinkingAfterS
			}
			if a.TimeoutS == 0 {
				a.TimeoutS = d.TimeoutS
			}
			if len(a.GoodbyePhrases) == 0 {
				a.GoodbyePhrases = d.GoodbyePhrases
			}
			if a.SilenceMs == 0 {
				a.SilenceMs = d.SilenceMs
			}
			if a.MaxCallMinutes == 0 {
				a.MaxCallMinutes = d.MaxCallMinutes
			}
			if a.Model == "" {
				a.Model = "hermes-agent"
			}
			return a, true
		}
	}
	return Agent{}, false
}
