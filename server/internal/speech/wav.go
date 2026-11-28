package speech

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// WAVToPCM decodes a 16-bit PCM WAV file into PCM16LE mono at SampleRate
// (24 kHz), downmixing channels and resampling linearly as needed. Other
// encodings (float, 24-bit, compressed) return an error; send those with
// InputFormat "wav" instead.
func WAVToPCM(b []byte) ([]byte, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, errors.New("wav: not a RIFF/WAVE file")
	}
	var (
		format, channels, bits uint16
		rate                   uint32
		data                   []byte
		haveFmt                bool
	)
	for off := 12; off+8 <= len(b); {
		id, size := string(b[off:off+4]), int(binary.LittleEndian.Uint32(b[off+4:off+8]))
		body := b[off+8 : min(off+8+size, len(b))]
		switch id {
		case "fmt ":
			if len(body) < 16 {
				return nil, errors.New("wav: short fmt chunk")
			}
			format = binary.LittleEndian.Uint16(body[0:2])
			channels = binary.LittleEndian.Uint16(body[2:4])
			rate = binary.LittleEndian.Uint32(body[4:8])
			bits = binary.LittleEndian.Uint16(body[14:16])
			if format == 0xFFFE && len(body) >= 26 { // WAVE_FORMAT_EXTENSIBLE: subformat
				format = binary.LittleEndian.Uint16(body[24:26])
			}
			haveFmt = true
		case "data":
			data = body
		}
		off += 8 + size + size%2 // chunks are word-aligned
	}
	switch {
	case !haveFmt || data == nil:
		return nil, errors.New("wav: missing fmt or data chunk")
	case format != 1 || bits != 16:
		return nil, fmt.Errorf("wav: need 16-bit PCM, got format %d with %d bits", format, bits)
	case channels == 0 || rate == 0:
		return nil, errors.New("wav: invalid channel count or sample rate")
	}

	// Downmix to mono.
	ch := int(channels)
	frames := len(data) / (2 * ch)
	mono := make([]float64, frames)
	for i := range frames {
		var sum float64
		for c := range ch {
			sum += float64(int16(binary.LittleEndian.Uint16(data[(i*ch+c)*2:])))
		}
		mono[i] = sum / float64(ch)
	}

	// Resample (linear interpolation) to SampleRate.
	outN := frames
	if int(rate) != SampleRate {
		outN = int(int64(frames) * SampleRate / int64(rate))
	}
	out := make([]byte, outN*2)
	step := float64(rate) / SampleRate
	for i := range outN {
		pos := float64(i) * step
		j := int(pos)
		v := mono[min(j, frames-1)]
		if j+1 < frames {
			v += (mono[j+1] - v) * (pos - float64(j))
		}
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(max(-32768, min(32767, v)))))
	}
	return out, nil
}
