package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	wavFormatPCM        = 1
	wavFormatExtensible = 0xFFFE
)

// EncodeWAV wraps s16le mono PCM in a canonical 44-byte RIFF/WAVE header. A
// trailing odd byte is dropped.
func EncodeWAV(pcm []byte, sampleRate int) []byte {
	data := pcm[:len(pcm)&^1]
	out := make([]byte, 44+len(data))
	copy(out[0:], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+len(data)))
	copy(out[8:], "WAVE")
	copy(out[12:], "fmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], wavFormatPCM)
	binary.LittleEndian.PutUint16(out[22:], 1) // channels
	binary.LittleEndian.PutUint32(out[24:], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[28:], uint32(sampleRate*2)) // byte rate
	binary.LittleEndian.PutUint16(out[32:], 2)                    // block align
	binary.LittleEndian.PutUint16(out[34:], 16)                   // bits per sample
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(len(data)))
	copy(out[44:], data)
	return out
}

// DecodeWAV reads a RIFF/WAVE file holding 16-bit PCM (plain or
// WAVE_FORMAT_EXTENSIBLE) and returns its samples as s16le mono plus the
// sample rate. Multi-channel audio is downmixed by averaging the channels.
// Unknown chunks (LIST, fact, …) are skipped. A data chunk whose size is 0,
// 0xFFFFFFFF or larger than the file (streamed WAV) is read to the end of the
// input. Any other encoding returns an error.
func DecodeWAV(data []byte) (pcm []byte, sampleRate int, err error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, errors.New("wav: not a RIFF/WAVE file")
	}
	var (
		haveFmt  bool
		channels int
		rate     int
		samples  []byte
		haveData bool
	)
	pos := 12
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		size := int64(binary.LittleEndian.Uint32(data[pos+4:]))
		start := pos + 8
		remaining := int64(len(data) - start)
		switch id {
		case "fmt ":
			if size < 16 || size > remaining {
				return nil, 0, errors.New("wav: truncated fmt chunk")
			}
			f := data[start : start+int(size)]
			format := binary.LittleEndian.Uint16(f[0:])
			if format == wavFormatExtensible && size >= 26 {
				// The sub-format GUID starts at offset 24; its first two bytes
				// carry the real format code.
				format = binary.LittleEndian.Uint16(f[24:])
			}
			channels = int(binary.LittleEndian.Uint16(f[2:]))
			rate = int(binary.LittleEndian.Uint32(f[4:]))
			bits := int(binary.LittleEndian.Uint16(f[14:]))
			if format != wavFormatPCM || bits != 16 {
				return nil, 0, fmt.Errorf("wav: unsupported encoding (format %d, %d bits); want 16-bit PCM", format, bits)
			}
			if channels < 1 || rate <= 0 {
				return nil, 0, fmt.Errorf("wav: bad fmt chunk (%d channels, %d Hz)", channels, rate)
			}
			haveFmt = true
		case "data":
			toEnd := size == 0 || size == 0xFFFFFFFF || size > remaining
			if toEnd {
				size = remaining
			}
			samples = data[start : start+int(size)]
			haveData = true
			if toEnd {
				pos = len(data)
				continue
			}
		}
		next := int64(start) + size + size&1 // chunks are word aligned
		if next > int64(len(data)) {
			break
		}
		pos = int(next)
	}
	if !haveFmt {
		return nil, 0, errors.New("wav: missing fmt chunk")
	}
	if !haveData {
		return nil, 0, errors.New("wav: missing data chunk")
	}
	block := 2 * channels
	frames := len(samples) / block
	if channels == 1 {
		return append([]byte(nil), samples[:frames*2]...), rate, nil
	}
	out := make([]byte, frames*2)
	for i := 0; i < frames; i++ {
		var sum int
		for c := 0; c < channels; c++ {
			sum += int(int16(binary.LittleEndian.Uint16(samples[i*block+2*c:])))
		}
		binary.LittleEndian.PutUint16(out[2*i:], uint16(int16(sum/channels)))
	}
	return out, rate, nil
}
