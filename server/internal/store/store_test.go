package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDevicesAndPairing(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()

	if err := s.InsertPairCode(ctx, "h1", "sam-iphone", now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertPairCode(ctx, "h2", "sam-iphone", now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	d := &Device{ID: "d_1", Name: "sam-iphone", Platform: "ios", PushEnv: "sandbox", SecretHash: "x", CreatedAt: now}

	tests := []struct {
		name string
		code string
		dev  string
		want error
	}{
		{"wrong name", "h1", "other", ErrNotFound},
		{"expired", "h2", "sam-iphone", ErrNotFound},
		{"ok", "h1", "sam-iphone", nil},
		{"reused", "h1", "sam-iphone", ErrNotFound},
	}
	for _, tt := range tests {
		dd := *d
		dd.Name = tt.dev
		if err := s.PairDevice(ctx, tt.code, &dd, now); !errors.Is(err, tt.want) {
			t.Fatalf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}

	// Re-pairing the same name replaces the device.
	if err := s.InsertPairCode(ctx, "h3", "sam-iphone", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	d2 := *d
	d2.ID = "d_2"
	if err := s.PairDevice(ctx, "h3", &d2, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetDevice(ctx, "d_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old device still there: %v", err)
	}
	if err := s.UpdateDeviceToken(ctx, "d_2", "abcd", "", "1.0", now); err != nil {
		t.Fatal(err)
	}
	got, err := s.FindDevice(ctx, "sam-iphone")
	if err != nil || got.PushToken != "abcd" || got.PushEnv != "sandbox" || got.AppVersion != "1.0" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestCallsTurnsEvents(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	c := &Call{ID: "c_1", DeviceID: "d_1", APIKeyName: "cli", Mode: "text", Priority: "normal", Status: "pushing", Attempt: 1, RequestJSON: "{}", CreatedAt: now}
	if err := s.InsertCall(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Status, c.EndReason, c.EndedAt = "ended", "completed", &now
	if err := s.UpdateCallState(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetCall(ctx, "c_1")
	if err != nil || got.Status != "ended" || got.EndReason != "completed" || got.EndedAt == nil {
		t.Fatalf("got %+v err %v", got, err)
	}
	if n, _ := s.CountCallsSince(ctx, "cli", now.Add(-time.Hour)); n != 1 {
		t.Fatalf("count = %d", n)
	}
	if err := s.InsertTurn(ctx, &Turn{ID: "t_1", CallID: "c_1", Idx: 1, SayJSON: `{"text":"hi"}`, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTurn(ctx, "t_1", `{"kind":"speech"}`, now); err != nil {
		t.Fatal(err)
	}
	turns, _ := s.ListTurns(ctx, "c_1")
	if len(turns) != 1 || turns[0].ResultJSON != `{"kind":"speech"}` {
		t.Fatalf("turns %+v", turns)
	}
	for _, typ := range []string{"call.pushing", "call.ringing"} {
		if err := s.InsertEvent(ctx, &Event{CallID: "c_1", Type: typ, DataJSON: "{}", TS: now}); err != nil {
			t.Fatal(err)
		}
	}
	evs, _ := s.ListEvents(ctx, "c_1", 1)
	if len(evs) != 1 || evs[0].Type != "call.ringing" {
		t.Fatalf("events %+v", evs)
	}
	if err := s.InsertRecording(ctx, &Recording{ID: "r_1", CallID: "c_1", Path: "/tmp/x.wav", DurationMs: 10, CreatedAt: now.Add(-8 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	paths, err := s.PurgeBefore(ctx, now.Add(-7*24*time.Hour))
	if err != nil || len(paths) != 1 {
		t.Fatalf("purge %v %v", paths, err)
	}
}
