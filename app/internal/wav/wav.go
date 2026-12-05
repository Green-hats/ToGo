// Package wav turns the audio a page records into the WAV file every speech
// API takes: 16-bit PCM, little endian, one channel.
//
// The page records through the webview's MediaRecorder, which hands back WebM
// or Ogg, or through a ScriptProcessor that hands back raw samples. Neither
// the browser nor MyGo can encode PCM without a codec, so the page converts it
// to 16 kHz PCM and sends base64 chunks, and this package assembles the header.
package wav

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// HeaderSize is the length of the header Encode writes.
const HeaderSize = 44

// SampleRate is the rate the app records and uploads at. DeepSeek's ASR takes
// 8000, 16000, 22050, 24000, 32000, 44100 and 48000; 16 kHz is what speech
// models are trained on and what keeps a recording small.
const SampleRate = 16000

// MaxSeconds is the longest recording the app makes, which is the ASR API's
// limit.
const MaxSeconds = 120

// MaxBytes is the size of a recording at SampleRate for MaxSeconds.
const MaxBytes = MaxSeconds*SampleRate*2 + HeaderSize

// ErrTooLong is returned when a recording would exceed the API's limit.
var ErrTooLong = errors.New("wav: the recording is too long")

// Encode wraps 16-bit PCM samples in a WAV header.
func Encode(samples []byte, sampleRate int) ([]byte, error) {
	if sampleRate <= 0 {
		sampleRate = SampleRate
	}
	if len(samples)%2 != 0 {
		return nil, fmt.Errorf("wav: %d bytes of samples is not a whole number of 16-bit samples", len(samples))
	}
	if len(samples) > MaxBytes {
		return nil, ErrTooLong
	}
	channels := 1
	bitsPerSample := 16
	byteRate := sampleRate * channels * bitsPerSample / 8
	blockAlign := channels * bitsPerSample / 8

	var b bytes.Buffer
	b.Grow(HeaderSize + len(samples))
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(samples)))
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16)) // PCM chunk size
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))  // PCM
	_ = binary.Write(&b, binary.LittleEndian, uint16(channels))
	_ = binary.Write(&b, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&b, binary.LittleEndian, uint32(byteRate))
	_ = binary.Write(&b, binary.LittleEndian, uint16(blockAlign))
	_ = binary.Write(&b, binary.LittleEndian, uint16(bitsPerSample))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(samples)))
	b.Write(samples)
	return b.Bytes(), nil
}

// DecodePCM reads the float samples a page sends as JSON numbers in the range
// -1 to 1, and returns them as 16-bit little-endian PCM, clamping anything
// louder than full scale.
func DecodePCM(samples []float64) []byte {
	out := make([]byte, len(samples)*2)
	for i, s := range samples {
		if s > 1 {
			s = 1
		} else if s < -1 {
			s = -1
		}
		// -1 maps to -32768, +1 to 32767, with rounding.
		v := int16(s * 32767)
		binary.LittleEndian.PutUint16(out[i*2:], uint16(v))
	}
	return out
}

// DecodeBase64Samples reads the compact form the page sends: an array of
// numbers, or a base64 string of little-endian int16 samples.
//
// A page that already has PCM (from AudioWorklet, or a WAV it recorded) sends
// the base64 form, which is half the size of JSON numbers.
func DecodeBase64Samples(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, err
	}
	if len(raw)%2 != 0 {
		return nil, fmt.Errorf("wav: %d bytes is not a whole number of samples", len(raw))
	}
	return raw, nil
}

// ParseSamples decodes either form of the page's samples.
func ParseSamples(raw json.RawMessage) ([]byte, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("wav: no samples")
	}
	if strings.HasPrefix(trimmed, "\"") {
		var encoded string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil, err
		}
		return DecodeBase64Samples(encoded)
	}
	var floats []float64
	if err := json.Unmarshal(raw, &floats); err != nil {
		return nil, err
	}
	return DecodePCM(floats), nil
}

// Duration reports how many seconds of audio samples hold.
func Duration(samples []byte, sampleRate int) float64 {
	if sampleRate <= 0 {
		sampleRate = SampleRate
	}
	return float64(len(samples)/2) / float64(sampleRate)
}
