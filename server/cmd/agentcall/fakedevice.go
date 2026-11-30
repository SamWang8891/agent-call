package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/client"
	"github.com/SamWang8891/agent-call/server/internal/fakedevice"
	"github.com/SamWang8891/agent-call/server/internal/model"
)

func init() {
	register("fake-device", "Act as a phone for end-to-end tests (server with apns.driver: fake)", runFakeDevice)
}

// micRepeat is how many listen windows a single --mic clip covers.
const micRepeat = 64

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func runFakeDevice(args []string) int {
	ctx, stop := signalContext()
	defer stop()
	return fakeDeviceMain(ctx, args, os.Stdout, os.Stderr)
}

func fakeDeviceMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fake-device", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", "", "agentcall server URL (default $AGENTCALL_URL)")
	deviceID := fs.String("device-id", "", "device id d_… (default $AGENTCALL_DEVICE_ID)")
	secret := fs.String("secret", "", "device secret ds_… (default $AGENTCALL_DEVICE_SECRET)")
	var mics stringList
	fs.Var(&mics, "mic", "WAV spoken at each listen; repeat the flag for several listens (the last one repeats)")
	out := fs.String("out", "", "write the downlink audio of each call to this WAV (24 kHz) when it ends")
	answerAfter := fs.Duration("answer-after", 0, "ring this long before answering (or declining)")
	decline := fs.Bool("decline", false, "decline every call")
	noAnswer := fs.Bool("no-answer", false, "let it ring until the ring timeout")
	offline := fs.Bool("offline", false, "take the push but never connect (undelivered push)")
	hangupAfter := fs.Duration("hangup-after", 0, "hang up this long after answering (0 = never)")
	realtime := fs.Bool("realtime", true, "pace mic audio at 20 ms per frame like a phone")
	count := fs.Int("count", 0, "exit after this many call attempts ended (0 = run until Ctrl-C)")
	pairCode := fs.String("pair-code", "", "pair first with this code (from agentcall device pair) and print the credentials")
	name := fs.String("name", "", "device name for --pair-code")
	appVersion := fs.String("app-version", "fake-1.0", "app_version sent in hello and at pairing")
	verbose := fs.Bool("v", false, "debug logging")
	if err := fs.Parse(args); err != nil {
		return 64
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 64
	}
	n := 0
	for _, b := range []bool{*decline, *noAnswer, *offline} {
		if b {
			n++
		}
	}
	if n > 1 {
		fmt.Fprintln(stderr, "use at most one of --decline, --no-answer, --offline")
		return 64
	}
	if *server == "" {
		*server = os.Getenv("AGENTCALL_URL")
	}
	if *deviceID == "" {
		*deviceID = os.Getenv("AGENTCALL_DEVICE_ID")
	}
	if *secret == "" {
		*secret = os.Getenv("AGENTCALL_DEVICE_SECRET")
	}
	if *server == "" {
		fmt.Fprintln(stderr, "no server: pass --server or set AGENTCALL_URL")
		return 64
	}

	if *pairCode != "" {
		if *name == "" {
			fmt.Fprintln(stderr, "--pair-code needs --name (the name the code was created for)")
			return 64
		}
		pr, err := client.New(*server, "").Pair(ctx, model.PairRequest{
			Code: *pairCode, Name: *name, Platform: "ios", VoIPToken: "fake", APNsEnv: "sandbox", AppVersion: *appVersion,
		})
		if err != nil {
			fmt.Fprintln(stderr, "pairing failed:", err)
			return 1
		}
		fmt.Fprintf(stdout, "paired %s\nAGENTCALL_DEVICE_ID=%s\nAGENTCALL_DEVICE_SECRET=%s\n", pr.Name, pr.DeviceID, pr.DeviceSecret)
		*deviceID, *secret = pr.DeviceID, pr.DeviceSecret
	}
	if *deviceID == "" || *secret == "" {
		fmt.Fprintln(stderr, "no device: pass --device-id and --secret (or AGENTCALL_DEVICE_ID, AGENTCALL_DEVICE_SECRET), or pair with --pair-code")
		return 64
	}

	clips, err := loadMics(mics)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	att := fakedevice.Attempt{Action: fakedevice.Answer, AnswerAfter: *answerAfter, Mic: clips, HangupAfter: *hangupAfter}
	switch {
	case *decline:
		att.Action = fakedevice.Decline
	case *noAnswer:
		att.Action = fakedevice.Ignore
	case *offline:
		att.Action = fakedevice.Offline
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	ended := 0
	d := fakedevice.New(fakedevice.Options{
		Server: *server, DeviceID: *deviceID, DeviceSecret: *secret,
		Script:     fakedevice.Always(att),
		Logger:     slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})),
		AppVersion: *appVersion,
		Realtime:   *realtime,
		OnCallEnd: func(l fakedevice.CallLog) {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(stdout, "call %s attempt %d: %s", l.CallID, l.Attempt, l.EndedBy)
			if l.EndReason != "" {
				fmt.Fprintf(stdout, " (%s)", l.EndReason)
			}
			if pcm := l.Audio(); *out != "" && len(pcm) > 0 {
				if err := writeFileAtomic(*out, audio.EncodeWAV(pcm, audio.PlayRate)); err != nil {
					fmt.Fprintf(stdout, "; writing %s: %v", *out, err)
				} else {
					fmt.Fprintf(stdout, "; wrote %.1f s of audio to %s", float64(len(pcm))/2/audio.PlayRate, *out)
				}
			}
			for _, e := range l.Errors {
				fmt.Fprintf(stdout, "\n  error: %s", e)
			}
			fmt.Fprintln(stdout)
			ended++
			if *count > 0 && ended >= *count {
				cancel()
			}
		},
	})
	if err := d.Run(runCtx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// loadMics decodes WAV files into 16 kHz PCM clips. The last clip repeats so
// one file answers every listen window.
func loadMics(paths []string) ([][]byte, error) {
	var clips [][]byte
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		pcm, rate, err := audio.DecodeWAV(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		clips = append(clips, audio.Resample(pcm, rate, audio.MicRate))
	}
	if len(clips) > 0 {
		last := clips[len(clips)-1]
		for range micRepeat {
			clips = append(clips, last)
		}
	}
	return clips, nil
}

func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agentcall-*.wav")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	merr := tmp.Chmod(0o644)
	cerr := tmp.Close()
	if err := errors.Join(werr, merr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
