package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os/exec"
	"testing"
	"time"
)

func TestInt16RoundTrip(t *testing.T) {
	samples := []int16{0, 1, -1, 32767, -32768, 1234, -4321}
	b := Int16ToBytes(samples)
	if len(b) != 2*len(samples) {
		t.Fatalf("len = %d, want %d", len(b), 2*len(samples))
	}
	if b[2] != 1 || b[3] != 0 {
		t.Fatalf("not little endian: % x", b[2:4])
	}
	got := BytesToInt16(append(b, 0x7f)) // odd trailing byte is ignored
	if len(got) != len(samples) {
		t.Fatalf("len = %d, want %d", len(got), len(samples))
	}
	for i := range samples {
		if got[i] != samples[i] {
			t.Fatalf("sample %d = %d, want %d", i, got[i], samples[i])
		}
	}
}

func TestWAVRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		pcm  []byte
		rate int
	}{
		{"tone 16k", Tone(440, 100, MicRate, 0.5), MicRate},
		{"noise 24k", Noise(50, PlayRate, 0.3, 7), PlayRate},
		{"empty", nil, 8000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wav := EncodeWAV(tt.pcm, tt.rate)
			if len(wav) != 44+len(tt.pcm) {
				t.Fatalf("wav len = %d, want %d", len(wav), 44+len(tt.pcm))
			}
			if string(wav[0:4]) != "RIFF" || string(wav[8:16]) != "WAVEfmt " || string(wav[36:40]) != "data" {
				t.Fatalf("bad header: %q", wav[:44])
			}
			pcm, rate, err := DecodeWAV(wav)
			if err != nil {
				t.Fatal(err)
			}
			if rate != tt.rate {
				t.Errorf("rate = %d, want %d", rate, tt.rate)
			}
			if !bytes.Equal(pcm, tt.pcm) && !(len(pcm) == 0 && len(tt.pcm) == 0) {
				t.Errorf("pcm differs after round trip")
			}
		})
	}
}

// wavBuilder writes arbitrary RIFF chunks for DecodeWAV tests.
type wavBuilder struct{ body bytes.Buffer }

func (w *wavBuilder) chunk(id string, payload []byte) *wavBuilder {
	w.body.WriteString(id)
	_ = binary.Write(&w.body, binary.LittleEndian, uint32(len(payload)))
	w.body.Write(payload)
	if len(payload)%2 == 1 {
		w.body.WriteByte(0)
	}
	return w
}

func (w *wavBuilder) rawChunk(id string, size uint32, payload []byte) *wavBuilder {
	w.body.WriteString(id)
	_ = binary.Write(&w.body, binary.LittleEndian, size)
	w.body.Write(payload)
	return w
}

func (w *wavBuilder) bytes() []byte {
	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(4+w.body.Len()))
	out.WriteString("WAVE")
	out.Write(w.body.Bytes())
	return out.Bytes()
}

func fmtChunk(format, channels uint16, rate uint32, bits uint16, extra []byte) []byte {
	var b bytes.Buffer
	block := channels * bits / 8
	_ = binary.Write(&b, binary.LittleEndian, format)
	_ = binary.Write(&b, binary.LittleEndian, channels)
	_ = binary.Write(&b, binary.LittleEndian, rate)
	_ = binary.Write(&b, binary.LittleEndian, rate*uint32(block))
	_ = binary.Write(&b, binary.LittleEndian, block)
	_ = binary.Write(&b, binary.LittleEndian, bits)
	b.Write(extra)
	return b.Bytes()
}

func extensibleExtra(subFormat uint16) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint16(22)) // cbSize
	_ = binary.Write(&b, binary.LittleEndian, uint16(16)) // valid bits
	_ = binary.Write(&b, binary.LittleEndian, uint32(3))  // channel mask
	_ = binary.Write(&b, binary.LittleEndian, subFormat)
	b.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71})
	return b.Bytes()
}

func TestDecodeWAV(t *testing.T) {
	stereo := Int16ToBytes([]int16{100, 300, -200, -400, 32767, 32767, -32768, -32768})
	stereoMono := Int16ToBytes([]int16{200, -300, 32767, -32768})
	mono := Int16ToBytes([]int16{1, 2, 3, 4})

	tests := []struct {
		name     string
		wav      []byte
		wantPCM  []byte
		wantRate int
		wantErr  bool
	}{
		{
			name: "LIST chunk with odd size before data, stereo downmix",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(1, 2, 22050, 16, nil)).
				chunk("LIST", []byte("INFOISFT\x05\x00\x00\x00Lavf\x00")).
				chunk("data", stereo).bytes(),
			wantPCM:  stereoMono,
			wantRate: 22050,
		},
		{
			name: "fmt with cbSize, fact and trailing LIST",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(1, 1, 16000, 16, []byte{0, 0})).
				chunk("fact", []byte{4, 0, 0, 0}).
				chunk("data", mono).
				chunk("LIST", []byte("INFOjunk")).bytes(),
			wantPCM:  mono,
			wantRate: 16000,
		},
		{
			name: "WAVE_FORMAT_EXTENSIBLE PCM stereo",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(0xFFFE, 2, 48000, 16, extensibleExtra(1))).
				chunk("data", stereo).bytes(),
			wantPCM:  stereoMono,
			wantRate: 48000,
		},
		{
			name: "streamed data size 0xFFFFFFFF",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(1, 1, 24000, 16, nil)).
				rawChunk("data", 0xFFFFFFFF, mono).bytes(),
			wantPCM:  mono,
			wantRate: 24000,
		},
		{
			name: "data size larger than file",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(1, 1, 24000, 16, nil)).
				rawChunk("data", 1000, append(mono, 9)).bytes(),
			wantPCM:  mono,
			wantRate: 24000,
		},
		{
			name: "float32 rejected",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(3, 1, 24000, 32, nil)).
				chunk("data", make([]byte, 16)).bytes(),
			wantErr: true,
		},
		{
			name: "8-bit PCM rejected",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(1, 1, 8000, 8, nil)).
				chunk("data", make([]byte, 16)).bytes(),
			wantErr: true,
		},
		{
			name: "extensible float rejected",
			wav: (&wavBuilder{}).
				chunk("fmt ", fmtChunk(0xFFFE, 1, 24000, 16, extensibleExtra(3))).
				chunk("data", make([]byte, 16)).bytes(),
			wantErr: true,
		},
		{
			name:    "missing data",
			wav:     (&wavBuilder{}).chunk("fmt ", fmtChunk(1, 1, 8000, 16, nil)).bytes(),
			wantErr: true,
		},
		{
			name:    "missing fmt",
			wav:     (&wavBuilder{}).chunk("data", mono).bytes(),
			wantErr: true,
		},
		{name: "not RIFF", wav: []byte("ID3\x04\x00\x00\x00\x00\x00\x00\x00\x00\x00"), wantErr: true},
		{name: "too short", wav: []byte("RIFF"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcm, rate, err := DecodeWAV(tt.wav)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got %d bytes at %d Hz", len(pcm), rate)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if rate != tt.wantRate {
				t.Errorf("rate = %d, want %d", rate, tt.wantRate)
			}
			if !bytes.Equal(pcm, tt.wantPCM) {
				t.Errorf("pcm = %v, want %v", BytesToInt16(pcm), BytesToInt16(tt.wantPCM))
			}
		})
	}
}

func TestResample(t *testing.T) {
	tests := []struct {
		name     string
		inLen    int // samples
		from, to int
		wantLen  int
	}{
		{"16k to 24k", 16000, 16000, 24000, 24000},
		{"24k to 16k", 24000, 24000, 16000, 16000},
		{"22050 to 24000", 22050, 22050, 24000, 24000},
		{"44100 to 24000 half second", 22050, 44100, 24000, 12000},
		{"one frame 16k to 24k", 320, 16000, 24000, 480},
		{"same rate", 1000, 24000, 24000, 1000},
		{"empty", 0, 16000, 24000, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := make([]byte, 2*tt.inLen)
			copy(in, Tone(300, tt.inLen*1000/tt.from+1, tt.from, 0.5))
			out := Resample(in, tt.from, tt.to)
			if got := len(out) / 2; got != tt.wantLen {
				t.Fatalf("len = %d samples, want %d", got, tt.wantLen)
			}
		})
	}

	t.Run("same rate returns a copy", func(t *testing.T) {
		in := Int16ToBytes([]int16{1, 2, 3})
		out := Resample(in, 16000, 16000)
		out[0] = 99
		if in[0] != 1 {
			t.Fatal("Resample(from == to) shares memory with its input")
		}
	})

	t.Run("constant stays constant", func(t *testing.T) {
		in := make([]int16, 1000)
		for i := range in {
			in[i] = 1000
		}
		for _, s := range BytesToInt16(Resample(Int16ToBytes(in), 16000, 24000)) {
			if s != 1000 {
				t.Fatalf("sample = %d, want 1000", s)
			}
		}
	})

	t.Run("ramp is interpolated", func(t *testing.T) {
		in := Int16ToBytes([]int16{0, 300, 600, 900})
		got := BytesToInt16(Resample(in, 2, 3))
		want := []int16{0, 200, 400, 600, 800, 900}
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	})

	t.Run("tone level kept", func(t *testing.T) {
		in := Tone(300, 1000, MicRate, 0.5)
		out := Resample(in, MicRate, PlayRate)
		a, b := RMSdBFS(BytesToInt16(in)), RMSdBFS(BytesToInt16(out))
		if math.Abs(a-b) > 0.2 {
			t.Fatalf("level changed from %.2f to %.2f dBFS", a, b)
		}
	})
}

func TestRMSdBFS(t *testing.T) {
	square := make([]int16, 320)
	for i := range square {
		square[i] = 32767
		if i%2 == 1 {
			square[i] = -32768
		}
	}
	tests := []struct {
		name  string
		frame []int16
		want  float64
		tol   float64
	}{
		{"empty", nil, -120, 0},
		{"digital silence", make([]int16, 320), -120, 0},
		{"full-scale square", square, 0, 0.01},
		{"full-scale sine", BytesToInt16(Tone(1000, 100, MicRate, 1))[400:1200], -3.01, 0.01},
		{"half-scale sine", BytesToInt16(Tone(1000, 100, MicRate, 0.5))[400:1200], -9.03, 0.01},
		{"one LSB", []int16{1, -1, 1, -1}, -90.31, 0.01},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RMSdBFS(tt.frame)
			if math.IsInf(got, 0) || math.IsNaN(got) {
				t.Fatalf("got %v", got)
			}
			if math.Abs(got-tt.want) > tt.tol {
				t.Fatalf("got %.3f dBFS, want %.3f ± %.3f", got, tt.want, tt.tol)
			}
		})
	}
}

func TestDurationMs(t *testing.T) {
	tests := []struct {
		bytes, rate, want int
	}{
		{640, MicRate, 20},
		{4800, PlayRate, 100},
		{32000, MicRate, 1000},
		{641, MicRate, 20},
		{100, 0, 0},
		{0, MicRate, 0},
	}
	for _, tt := range tests {
		if got := DurationMs(tt.bytes, tt.rate); got != tt.want {
			t.Errorf("DurationMs(%d, %d) = %d, want %d", tt.bytes, tt.rate, got, tt.want)
		}
	}
}

func TestGenerators(t *testing.T) {
	tone := BytesToInt16(Tone(440, 100, MicRate, 0.8))
	if len(tone) != 1600 {
		t.Fatalf("tone len = %d, want 1600", len(tone))
	}
	if tone[0] != 0 || tone[len(tone)-1] != 0 {
		t.Errorf("tone does not fade: first %d last %d", tone[0], tone[len(tone)-1])
	}
	var peak int16
	for _, s := range tone {
		if s > peak {
			peak = s
		}
	}
	if peak < 26000 || peak > 26300 {
		t.Errorf("tone peak = %d, want about 26214", peak)
	}

	if s := Silence(20, MicRate); len(s) != 640 || bytes.Count(s, []byte{0}) != 640 {
		t.Errorf("silence wrong: len %d", len(s))
	}

	a, b := Noise(100, MicRate, 0.1, 42), Noise(100, MicRate, 0.1, 42)
	if !bytes.Equal(a, b) {
		t.Error("noise with the same seed differs")
	}
	if bytes.Equal(a, Noise(100, MicRate, 0.1, 43)) {
		t.Error("noise with different seeds is equal")
	}
	for _, s := range BytesToInt16(a) {
		if s > 3277 || s < -3277 {
			t.Fatalf("noise sample %d above amplitude", s)
		}
	}
	want := 20 * math.Log10(0.1/math.Sqrt(3))
	if got := RMSdBFS(BytesToInt16(a)); math.Abs(got-want) > 0.5 {
		t.Errorf("noise level = %.2f dBFS, want about %.2f", got, want)
	}
}

func TestFFmpegDecode(t *testing.T) {
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("wav 16k to 24k", func(t *testing.T) {
		in := Tone(440, 1000, MicRate, 0.5)
		out, err := FFmpegDecode(ctx, path, EncodeWAV(in, MicRate), PlayRate)
		if err != nil {
			t.Fatal(err)
		}
		got := len(out) / 2
		if got < 23500 || got > 24500 {
			t.Fatalf("got %d samples, want about 24000", got)
		}
		a, b := RMSdBFS(BytesToInt16(in)), RMSdBFS(BytesToInt16(out))
		if math.Abs(a-b) > 0.5 {
			t.Fatalf("level changed from %.2f to %.2f dBFS", a, b)
		}
	})

	t.Run("default path", func(t *testing.T) {
		out, err := FFmpegDecode(ctx, "", EncodeWAV(Tone(440, 200, PlayRate, 0.5), PlayRate), PlayRate)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 2*4800 {
			t.Fatalf("got %d bytes, want %d", len(out), 2*4800)
		}
	})

	t.Run("garbage input", func(t *testing.T) {
		if _, err := FFmpegDecode(ctx, path, []byte("definitely not audio"), PlayRate); err == nil {
			t.Fatal("want error")
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		if _, err := FFmpegDecode(ctx, "/nonexistent/ffmpeg", []byte("x"), PlayRate); err == nil {
			t.Fatal("want error")
		}
	})
}
