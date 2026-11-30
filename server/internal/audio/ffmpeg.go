package audio

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// FFmpegDecode converts any audio ffmpeg understands (mp3, wav, ogg, …) to
// s16le mono PCM at sampleRate. The input is fed on stdin and the PCM read from
// stdout. ffmpegPath "" means "ffmpeg" from PATH. Formats that need a seekable
// input (for example mp4/m4a with the index at the end) may fail.
func FFmpegDecode(ctx context.Context, ffmpegPath string, input []byte, sampleRate int) ([]byte, error) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if sampleRate <= 0 {
		return nil, fmt.Errorf("ffmpeg: bad sample rate %d", sampleRate)
	}
	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-i", "pipe:0",
		"-vn",
		"-f", "s16le", "-acodec", "pcm_s16le", "-ac", "1", "-ar", strconv.Itoa(sampleRate),
		"pipe:1",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("ffmpeg: %w", ctxErr)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500]
		}
		if msg == "" {
			return nil, fmt.Errorf("ffmpeg: %w", err)
		}
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, msg)
	}
	out := stdout.Bytes()
	return out[:len(out)&^1], nil
}
