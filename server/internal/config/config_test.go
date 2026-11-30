package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadExampleConfig(t *testing.T) {
	t.Setenv("AGENTCALL_SERVER_SECRET", "0123456789abcdef0123")
	cfg, err := Load(filepath.Join("..", "..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APNs.Driver != "real" || cfg.Ring.TimeoutS != 45 || cfg.STT.Providers["groq"].Model != "whisper-large-v3" {
		t.Fatalf("unexpected values: %+v", cfg)
	}
	if err := cfg.RequireServerSecret(); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string // substring of the error, "" = valid
	}{
		{"empty file uses defaults", "", ""},
		{"ring timeout too long", "ring: { timeout_s: 60 }", "ring.timeout_s"},
		{"retry gap too long", "ring: { retry_gap_s: 180 }", "retry_gap_s"},
		{"bad driver", "apns: { driver: nope }", "apns.driver"},
		{"real driver needs key", "apns: { driver: real }", "team_id"},
		{"bad api key hash", "api_keys: [{ name: a, sha256: xyz }]", "sha256"},
		{"unknown field", "listne: x", "field listne not found"},
		{"bad quiet hours", "policy: { quiet_hours: { start: '25:00', end: '07:00' } }", "HH:MM"},
		{"stt default missing", "stt: { default: x, providers: { local: { base_url: http://a } } }", "stt.default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.yaml")
			os.WriteFile(p, []byte(tt.yaml), 0o600)
			_, err := Load(p)
			if tt.want == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("error %v, want it to mention %q", err, tt.want)
			}
		})
	}
}
