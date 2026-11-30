package call

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SamWang8891/agent-call/server/internal/audio"
	"github.com/SamWang8891/agent-call/server/internal/ids"
	"github.com/SamWang8891/agent-call/server/internal/media"
	"github.com/SamWang8891/agent-call/server/internal/model"
	"github.com/SamWang8891/agent-call/server/internal/store"
	"github.com/SamWang8891/agent-call/server/internal/stt"
	"github.com/SamWang8891/agent-call/server/internal/textproc"
	"github.com/SamWang8891/agent-call/server/internal/tts"
	"github.com/SamWang8891/agent-call/server/internal/vad"
)

// ttsError marks a say that could not be rendered; the turn goes on without it.
type ttsError struct{ err error }

func (e *ttsError) Error() string { return "tts_failed: " + e.err.Error() }
func (e *ttsError) Unwrap() error { return e.err }

// turn runs one turn, surviving up to three socket drops. newRow=false reuses
// the current turn row (announce repeats).
func (c *callRun) turn(idx int, t model.Turn, newRow bool) (model.TurnResult, error) {
	c.lastTurn = idx
	if newRow || c.curTurnID == "" {
		c.curTurnID = c.insertTurn(idx, t)
	}
	for restarts := 0; ; restarts++ {
		res, err := c.turnOnce(idx, t)
		switch {
		case errors.Is(err, errDisconnected):
			if restarts < 3 && c.waitReconnect() {
				continue
			}
			err = fmt.Errorf("phone connection lost: %w", err)
		case errors.Is(err, errReconnected):
			if restarts < 3 {
				continue
			}
		}
		switch {
		case err == nil:
			c.finishTurn(c.curTurnID, res)
		case errors.Is(err, errUserHangup):
			c.finishTurn(c.curTurnID, model.TurnResult{Kind: model.KindHangup})
		}
		return res, err
	}
}

func (c *callRun) turnOnce(idx int, t model.Turn) (model.TurnResult, error) {
	res := model.TurnResult{Kind: model.KindNone}
	c.pendingDTMF = ""
	if c.callerHangup != nil {
		return res, errCallerHangup
	}
	if t.Say != nil {
		c.setStatus(model.StatusPlaying)
		c.emit(model.EvPlaying, map[string]any{"turn": idx})
		var src <-chan chunk
		pctx, cancel := context.WithCancel(c.ctx)
		if idx == 1 && c.firstPCM != nil {
			src = fromPCM(c.firstPCM)
		} else {
			src = c.renderStream(pctx, t.Say)
		}
		err := c.play(src, t.Listen != nil)
		cancel()
		var te *ttsError
		if errors.As(err, &te) {
			c.log.Warn("say failed", "turn", idx, "err", te.err)
			res.Error = te.Error()
			c.send(media.Msg{Type: media.TypeEarcon, Name: media.EarconError})
		} else if err != nil {
			return res, err
		}
	}
	if t.Listen == nil {
		return res, nil
	}
	reprompt, _ := t.Listen.RepromptSay(c.e.cfg.ListenDefaults.Reprompt)
	reprompted := false
	for {
		if d := strings.ReplaceAll(c.pendingDTMF, "#", ""); d != "" {
			res.Kind, res.DTMF = model.KindDTMF, model.Ptr(d)
			return res, nil
		}
		lr, err := c.listen(idx, t.Listen)
		if err != nil {
			return res, err
		}
		r := c.process(lr, t.Listen)
		if r.Kind == model.KindNoSpeech && reprompt != nil && !reprompted {
			reprompted = true
			c.setStatus(model.StatusPlaying)
			pctx, cancel := context.WithCancel(c.ctx)
			err := c.play(c.renderStream(pctx, reprompt), true)
			cancel()
			if err != nil && !isTTS(err) {
				return res, err
			}
			continue
		}
		if r.Error == "" {
			r.Error = res.Error
		}
		return r, nil
	}
}

func isTTS(err error) bool {
	var te *ttsError
	return errors.As(err, &te)
}

// sayOnly plays a sentence with no listening (goodbye, timeout, errors).
func (c *callRun) sayOnly(say *model.Say) error {
	if c.sess.Active() == nil {
		return errDisconnected
	}
	c.setStatus(model.StatusPlaying)
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	err := c.play(c.renderStream(ctx, say), false)
	if err != nil && !isTTS(err) {
		c.log.Info("say aborted", "err", err)
	}
	return err
}

// ---- playback ----

type chunk struct {
	pcm []byte
	err error
}

func fromPCM(pcm []byte) <-chan chunk {
	ch := make(chan chunk, 1)
	ch <- chunk{pcm: pcm}
	close(ch)
	return ch
}

// play streams 24 kHz PCM to the phone, paced a little ahead of real time,
// and waits until the phone says it has played it. A "#" skips the rest when
// a listen follows. Other digits are kept in pendingDTMF.
func (c *callRun) play(src <-chan chunk, willListen bool) error {
	c.seq++
	seq := c.seq
	c.send(media.Msg{Type: media.TypePlayStart, Seq: seq, SampleRate: media.DownlinkRate})
	if !c.speechEndAt.IsZero() {
		c.e.d.Metrics.TurnGap.Observe(time.Since(c.speechEndAt).Seconds())
		c.speechEndAt = time.Time{}
	}
	start := time.Now()
	var sent time.Duration
	var queue []byte
	var renderErr error
	srcDone := false
	lead := c.e.t.PlaybackLead
	bytesPerSec := media.DownlinkRate * 2

	for {
		for len(queue) > 0 && sent-time.Since(start) < lead {
			n := min(len(queue), media.DownlinkMaxFrame)
			if err := c.sess.SendAudio(context.WithoutCancel(c.ctx), queue[:n]); err != nil {
				c.log.Debug("send audio failed", "err", err)
			}
			queue = queue[n:]
			sent += time.Duration(n) * time.Second / time.Duration(bytesPerSec)
		}
		if srcDone && len(queue) == 0 {
			break
		}
		var wake <-chan time.Time
		if len(queue) > 0 {
			wake = time.After(sent - lead - time.Since(start))
		}
		recv := src
		if srcDone {
			recv = nil
		}
		select {
		case ch, ok := <-recv:
			switch {
			case !ok:
				srcDone = true
			case ch.err != nil:
				renderErr = ch.err
				srcDone = true
			default:
				pcm := ch.pcm
				if len(pcm)%2 == 1 {
					pcm = pcm[:len(pcm)-1]
				}
				queue = append(queue, pcm...)
			}
		case <-wake:
		case in := <-c.sess.Inbound():
			if skip, err := c.playInbound(in, willListen); err != nil {
				return err
			} else if skip {
				return nil
			}
		case cmd := <-c.cmds:
			c.queueCmd(cmd)
			if c.callerHangup != nil {
				return errCallerHangup
			}
		case <-c.ctx.Done():
			return errShutdown
		}
	}
	c.send(media.Msg{Type: media.TypePlayEnd, Seq: seq})

	deadline := time.NewTimer(time.Until(start.Add(sent + c.e.t.PlaybackDoneSlack)))
	defer deadline.Stop()
	for {
		select {
		case in := <-c.sess.Inbound():
			if in.Msg != nil && in.Msg.Type == media.TypePlaybackDone && in.Msg.Seq == seq {
				return wrapTTS(renderErr)
			}
			if skip, err := c.playInbound(in, willListen); err != nil {
				return err
			} else if skip {
				return nil
			}
		case cmd := <-c.cmds:
			c.queueCmd(cmd)
			if c.callerHangup != nil {
				return errCallerHangup
			}
		case <-deadline.C:
			c.log.Warn("no playback_done from phone, going on", "seq", seq)
			return wrapTTS(renderErr)
		case <-c.ctx.Done():
			return errShutdown
		}
	}
}

func wrapTTS(err error) error {
	if err == nil {
		return nil
	}
	return &ttsError{err: err}
}

// playInbound handles inbound traffic during playback. skip=true means "#"
// was pressed and the caller should move on to listening.
func (c *callRun) playInbound(in media.Inbound, willListen bool) (bool, error) {
	if in.Msg != nil && in.Msg.Type == media.TypeDTMF && in.Conn.ID() == c.activeConn {
		if willListen && strings.Contains(in.Msg.Digits, "#") {
			c.log.Info("playback skipped with #")
			return true, nil
		}
		c.pendingDTMF += in.Msg.Digits
		return false, nil
	}
	return false, c.common(in)
}

// ---- listening ----

type listenResult struct {
	kind     string
	pcm      []byte
	dtmf     string
	voicedMs int
}

const frameMs = 20

func (c *callRun) listen(idx int, l *model.Listen) (listenResult, error) {
	c.seq++
	seq := c.seq
	c.send(media.Msg{Type: media.TypeListen, Seq: seq, Cue: "beep", MaxSeconds: l.MaxSeconds})
	c.setStatus(model.StatusListening)
	c.emit(model.EvListening, map[string]any{"turn": idx})

	v := vad.NewEnergy(vad.EnergyConfig{SilenceMs: l.SilenceMs})
	maxFrames := l.MaxSeconds * 1000 / frameMs
	noSpeechFrames := l.NoSpeechTimeoutS * 1000 / frameMs
	silenceFrames := l.SilenceMs / frameMs

	var (
		pcm        []byte
		buf        []byte
		frames     int
		started    bool
		startFrame int
		endFrame   int
		kind       string
		digits     string
		muted      bool
		bySilence  bool // ended by the VAD (trailing silence can be trimmed)
	)
	lastAudio := time.Now()
	wallCap := time.Now().Add(time.Duration(l.MaxSeconds)*time.Second + 20*time.Second)
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()

	stop := func() { c.send(media.Msg{Type: media.TypeStopListening, Seq: seq}) }

loop:
	for {
		select {
		case <-c.ctx.Done():
			return listenResult{}, errShutdown
		case cmd := <-c.cmds:
			c.queueCmd(cmd)
			if c.callerHangup != nil {
				stop()
				return listenResult{}, errCallerHangup
			}
		case <-tick.C:
			if !muted && time.Since(lastAudio) > c.e.t.NoAudioTimeout {
				c.log.Warn("no audio from phone while listening", "frames", frames)
				kind = model.KindNoSpeech
				if started {
					kind, endFrame = model.KindSpeech, frames
				}
				break loop
			}
			if time.Now().After(wallCap) {
				kind = model.KindNoSpeech
				if started {
					kind, endFrame = model.KindSpeech, frames
				}
				break loop
			}
		case in := <-c.sess.Inbound():
			if in.Audio != nil {
				if in.Conn.ID() != c.activeConn {
					continue
				}
				lastAudio = time.Now()
				buf = append(buf, in.Audio...)
				for len(buf) >= media.UplinkFrameBytes {
					frame := buf[:media.UplinkFrameBytes]
					buf = buf[media.UplinkFrameBytes:]
					frames++
					pcm = append(pcm, frame...)
					switch v.Process(audio.BytesToInt16(frame)) {
					case vad.SpeechStart:
						started = true
						startFrame = max(0, frames-3)
						c.emit(model.EvSpeechStarted, map[string]any{"turn": idx})
					case vad.SpeechEnd:
						endFrame = frames
						kind = model.KindSpeech
						bySilence = true
						c.emit(model.EvSpeechEnded, map[string]any{"turn": idx})
						break loop
					}
					if !started && frames >= noSpeechFrames {
						kind = model.KindNoSpeech
						break loop
					}
					if frames >= maxFrames {
						kind, endFrame = model.KindNoSpeech, frames
						if started {
							kind = model.KindSpeech
						}
						break loop
					}
				}
				continue
			}
			if in.Msg != nil && in.Conn.ID() == c.activeConn {
				switch in.Msg.Type {
				case media.TypeDTMF:
					if d := strings.ReplaceAll(in.Msg.Digits, "#", ""); d != "" {
						digits, kind = d, model.KindDTMF
						break loop
					}
					continue
				case media.TypeMuted:
					muted = in.Msg.On != nil && *in.Msg.On
					lastAudio = time.Now()
					continue
				}
			}
			if err := c.common(in); err != nil {
				if !errors.Is(err, errDisconnected) {
					stop()
				}
				return listenResult{}, err
			}
		}
	}
	stop()

	lr := listenResult{kind: kind, dtmf: digits, voicedMs: v.VoicedMs()}
	if kind == model.KindSpeech {
		if lr.voicedMs < c.e.cfg.STT.MinSpeechMs {
			lr.kind = model.KindNoSpeech
			return lr, nil
		}
		// Keep 300 ms before speech started and 300 ms after it ended.
		from := max(0, startFrame-15) * media.UplinkFrameBytes
		to := endFrame
		if bySilence && to > silenceFrames {
			to = to - silenceFrames + 15
		}
		to = min(frames, max(to, startFrame+1)) * media.UplinkFrameBytes
		if from < to {
			lr.pcm = pcm[from:to]
		} else {
			lr.pcm = pcm
		}
		c.send(media.Msg{Type: media.TypeEarcon, Name: media.EarconProcessing, Loop: true})
		c.setStatus(model.StatusProcessing)
		c.emit(model.EvProcessing, map[string]any{"turn": idx})
		c.speechEndAt = time.Now()
	}
	return lr, nil
}

// process turns captured speech into the result: recording and/or text.
func (c *callRun) process(lr listenResult, l *model.Listen) model.TurnResult {
	res := model.TurnResult{Kind: lr.kind, DurationMs: audio.DurationMs(len(lr.pcm), media.UplinkRate)}
	switch lr.kind {
	case model.KindDTMF:
		res.DTMF = model.Ptr(lr.dtmf)
		return res
	case model.KindSpeech:
	default:
		return res
	}
	if l.Wants("audio") {
		if rid, url, err := c.saveRecording(lr.pcm, res.DurationMs); err != nil {
			c.log.Error("save recording", "err", err)
			res.Error = "recording_failed: " + err.Error()
		} else {
			res.RecordingID, res.AudioURL = model.Ptr(rid), model.Ptr(url)
		}
	}
	if !l.Wants("text") {
		return res
	}
	tr, ok := c.e.d.STT[l.STT]
	if !ok {
		res.Error = fmt.Sprintf("stt_failed: unknown STT provider %q", l.STT)
		return res
	}
	ctx, cancel := context.WithTimeout(c.ctx, 90*time.Second)
	defer cancel()
	t0 := time.Now()
	out, err := tr.Transcribe(ctx, stt.Request{PCM: lr.pcm, Language: l.Language, Prompt: l.Prompt})
	lat := time.Since(t0)
	c.e.d.Metrics.STTSecs.WithLabelValues(l.STT).Observe(lat.Seconds())
	if err != nil {
		c.log.Warn("stt failed", "provider", l.STT, "err", err)
		res.Error = "stt_failed: " + err.Error()
		return res
	}
	lang := out.Language
	if lang == "" {
		lang = l.Language
	}
	text := textproc.ConvertForLanguage(c.e.d.Converter, lang, out.Text)
	sum := sha256.Sum256([]byte(text))
	if c.e.d.Hallucination != nil && c.e.d.Hallucination.Match(text) {
		c.log.Info("stt result dropped as hallucination", "chars", len([]rune(text)), "sha256", hex.EncodeToString(sum[:6]))
		res.Kind = model.KindNoSpeech
		return res
	}
	c.log.Info("stt", "provider", l.STT, "latency_ms", lat.Milliseconds(), "chars", len([]rune(text)), "sha256", hex.EncodeToString(sum[:6]))
	res.Text, res.Language = model.Ptr(text), model.Ptr(lang)
	res.STTProvider, res.STTLatencyMs = model.Ptr(l.STT), model.Ptr(int(lat.Milliseconds()))
	return res
}

func (c *callRun) saveRecording(pcm []byte, durMs int) (string, string, error) {
	rid := ids.New(ids.Recording)
	dir := filepath.Join(c.e.cfg.Storage.RecordingsDir, c.id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", "", err
	}
	path := filepath.Join(dir, rid+".wav")
	if err := os.WriteFile(path, audio.EncodeWAV(pcm, media.UplinkRate), 0o640); err != nil {
		return "", "", err
	}
	rec := &store.Recording{ID: rid, CallID: c.id, TurnID: c.curTurnID, Path: path, DurationMs: durMs, CreatedAt: time.Now()}
	if err := c.e.d.Store.InsertRecording(context.WithoutCancel(c.ctx), rec); err != nil {
		return "", "", err
	}
	return rid, strings.TrimRight(c.e.cfg.PublicBaseURL, "/") + "/v1/recordings/" + rid + ".wav", nil
}

// ---- rendering ----

func (c *callRun) synth(name string) (tts.Synthesizer, string, error) {
	if name == "" {
		name = c.e.cfg.TTS.Default
	}
	s, ok := c.e.d.TTS[name]
	if !ok {
		return nil, name, fmt.Errorf("unknown TTS provider %q", name)
	}
	return s, name, nil
}

// renderAll renders a whole say to 24 kHz PCM.
func (c *callRun) renderAll(ctx context.Context, say *model.Say) ([]byte, error) {
	var out []byte
	for ch := range c.renderStream(ctx, say) {
		if ch.err != nil {
			return nil, ch.err
		}
		out = append(out, ch.pcm...)
	}
	if len(out) == 0 {
		return nil, errors.New("rendered audio is empty")
	}
	return out, nil
}

// renderStream renders sentence by sentence so playback can start after the
// first one. Audio inputs come out as a single chunk.
func (c *callRun) renderStream(ctx context.Context, say *model.Say) <-chan chunk {
	ch := make(chan chunk, 4)
	go func() {
		defer close(ch)
		emit := func(k chunk) bool {
			select {
			case ch <- k:
				return true
			case <-ctx.Done():
				return false
			}
		}
		switch {
		case say.Text != "":
			s, name, err := c.synth(say.TTS)
			if err != nil {
				emit(chunk{err: err})
				return
			}
			parts := textproc.SplitSentences(say.Text)
			if len(parts) == 0 {
				parts = []string{say.Text}
			}
			for _, p := range parts {
				t0 := time.Now()
				pcm, err := s.Synthesize(ctx, p, say.Voice)
				c.e.d.Metrics.TTSSecs.WithLabelValues(name).Observe(time.Since(t0).Seconds())
				if err != nil {
					emit(chunk{err: err})
					return
				}
				if !emit(chunk{pcm: pcm}) {
					return
				}
			}
		case say.AudioBase64 != "":
			raw, err := base64.StdEncoding.DecodeString(say.AudioBase64)
			if err != nil {
				emit(chunk{err: fmt.Errorf("audio_base64: %w", err)})
				return
			}
			pcm, err := audio.FFmpegDecode(ctx, c.e.cfg.FFmpegPath, raw, media.DownlinkRate)
			if err != nil {
				emit(chunk{err: err})
				return
			}
			emit(chunk{pcm: pcm})
		case say.AudioURL != "":
			raw, err := fetch(ctx, say.AudioURL)
			if err != nil {
				emit(chunk{err: err})
				return
			}
			pcm, err := audio.FFmpegDecode(ctx, c.e.cfg.FFmpegPath, raw, media.DownlinkRate)
			if err != nil {
				emit(chunk{err: err})
				return
			}
			emit(chunk{pcm: pcm})
		default:
			emit(chunk{err: errors.New("empty say")})
		}
	}()
	return ch
}

const maxAudioDownload = 25 << 20

func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("audio_url: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("audio_url: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAudioDownload+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxAudioDownload {
		return nil, errors.New("audio_url: file larger than 25 MB")
	}
	return b, nil
}
