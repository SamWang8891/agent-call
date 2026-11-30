package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/apns"
	"github.com/SamWang8891/agent-call/server/internal/config"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/push"
)

func init() {
	register("test-push", "Send one VoIP push straight to a token (M0, no database)", runTestPush)
}

func runTestPush(args []string) int {
	fs := flag.NewFlagSet("test-push", flag.ContinueOnError)
	token := fs.String("token", "", "hex VoIP token shown in the app (required)")
	env := fs.String("env", "sandbox", "sandbox (Xcode debug build) or production (TestFlight / Ad Hoc)")
	cfgPath := fs.String("config", "", "config file for apns.* (optional)")
	keyPath := fs.String("key", "", "AuthKey_XXXX.p8 (default: apns.key_path, or the only secrets/AuthKey_*.p8)")
	keyID := fs.String("key-id", "", "APNs key id (default: from config or the key file name)")
	teamID := fs.String("team-id", "", "Apple team id (default: from config)")
	bundleID := fs.String("bundle-id", "", "app bundle id (default: from config)")
	caller := fs.String("caller", "Agent Call 測試", "caller name on the call screen")
	handle := fs.String("handle", "agentcall", "CXHandle value")
	handleType := fs.String("handle-type", "generic", "generic | phone | email")
	priority := fs.String("priority", "normal", "normal | urgent")
	ringTimeout := fs.Int("ring-timeout", 45, "seconds the app lets it ring")
	alarmIn := fs.Int("alarm-in", 0, "seconds from now for alarm_at (AlarmKit test); 0 = no alarm")
	cancel := fs.String("cancel", "", "send a cancel push for this call id instead of a call")
	if err := fs.Parse(args); err != nil {
		return 64
	}
	if *token == "" {
		fmt.Fprintln(os.Stderr, "--token is required (copy it from the app)")
		return 64
	}
	if *env != "sandbox" && *env != "production" {
		fmt.Fprintln(os.Stderr, "--env must be sandbox or production")
		return 64
	}

	cfg := config.Default()
	if *cfgPath != "" {
		c, err := config.Load(*cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg = c
	}
	pick := func(flagVal, cfgVal, def string) string {
		if flagVal != "" {
			return flagVal
		}
		if cfgVal != "" {
			return cfgVal
		}
		return def
	}
	kp := pick(*keyPath, cfg.APNs.KeyPath, "")
	if kp == "" {
		matches, _ := filepath.Glob("secrets/AuthKey_*.p8")
		if len(matches) == 0 {
			matches, _ = filepath.Glob("../secrets/AuthKey_*.p8")
		}
		if len(matches) != 1 {
			fmt.Fprintf(os.Stderr, "pass --key (found %d keys in secrets/)\n", len(matches))
			return 64
		}
		kp = matches[0]
	}
	kid := pick(*keyID, cfg.APNs.KeyID, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(kp), "AuthKey_"), ".p8"))
	team := pick(*teamID, cfg.APNs.TeamID, "8394H9L6SY")
	bundle := pick(*bundleID, cfg.APNs.BundleID, "tw.smashit.agentcall")

	key, err := apns.LoadKey(kp)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := apns.New(apns.Config{TeamID: team, KeyID: kid, Key: key, BundleID: bundle, AckTimeout: 10 * time.Second}, nil)

	var p push.Payload
	if *cancel != "" {
		p = push.Payload{V: 1, Type: "cancel", CallID: *cancel}
	} else {
		callID := ids.New(ids.Call)
		p = push.Payload{
			V: 1, Type: "call", CallID: callID, Attempt: 1, CallerName: *caller,
			Handle: *handle, HandleType: *handleType, Mode: "announce", Priority: *priority,
			RingTimeoutS: *ringTimeout, WSURL: "wss://invalid.example/v1/media/" + callID, CallToken: "m0",
		}
		if *alarmIn > 0 {
			p.AlarmAt = time.Now().Add(time.Duration(*alarmIn) * time.Second).Unix()
		}
		fmt.Println("call_id:", callID)
	}
	fmt.Printf("sending to %s… (%s, topic %s.voip, key %s, team %s)\n", short(*token), *env, bundle, kid, team)
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	if err := client.Push(ctx, push.Target{Token: *token, Env: *env}, p); err != nil {
		fmt.Fprintln(os.Stderr, "push failed:", err)
		if errors.Is(err, push.ErrBadToken) {
			fmt.Fprintln(os.Stderr, "hint: a debug (Xcode) build needs --env sandbox, TestFlight/Ad Hoc needs --env production")
		}
		return 1
	}
	fmt.Println("accepted by APNs (HTTP 200)")
	return 0
}

func short(tok string) string {
	if len(tok) > 8 {
		return tok[:8] + "…"
	}
	return tok
}
