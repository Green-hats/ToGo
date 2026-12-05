package wav

import (
	"encoding/binary"
	"encoding/json"
	"testing"
)

func TestEncodeHeader(t *testing.T) {
	samples := make([]byte, 3200) // 100 ms at 16 kHz
	file, err := Encode(samples, 16000)
	if err != nil {
		t.Fatal(err)
	}
	if len(file) != HeaderSize+len(samples) {
		t.Fatalf("length = %d", len(file))
	}
	if string(file[0:4]) != "RIFF" || string(file[8:12]) != "WAVE" || string(file[12:16]) != "fmt " {
		t.Fatalf("header = %q", file[:16])
	}
	if got := binary.LittleEndian.Uint32(file[4:8]); got != uint32(36+len(samples)) {
		t.Fatalf("riff size = %d", got)
	}
	if got := binary.LittleEndian.Uint32(file[24:28]); got != 16000 {
		t.Fatalf("sample rate = %d", got)
	}
	if got := binary.LittleEndian.Uint16(file[34:36]); got != 16 {
		t.Fatalf("bits = %d", got)
	}
	if got := binary.LittleEndian.Uint32(file[40:44]); got != uint32(len(samples)) {
		t.Fatalf("data size = %d", got)
	}
}

func TestEncodeRejectsOddSamples(t *testing.T) {
	if _, err := Encode([]byte{1, 2, 3}, 16000); err == nil {
		t.Fatal("expected an error for a partial sample")
	}
}

func TestEncodeRejectsTooLong(t *testing.T) {
	long := make([]byte, MaxBytes+2)
	if _, err := Encode(long, 16000); err != ErrTooLong {
		t.Fatalf("err = %v", err)
	}
}

func TestDecodePCMClamps(t *testing.T) {
	pcm := DecodePCM([]float64{0, 1, -1, 2, -2})
	if len(pcm) != 10 {
		t.Fatalf("length = %d", len(pcm))
	}
	values := make([]int16, 5)
	for i := range values {
		values[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	if values[0] != 0 || values[1] != 32767 || values[2] != -32767 {
		t.Fatalf("values = %v", values)
	}
	if values[3] != 32767 || values[4] != -32767 {
		t.Fatalf("out-of-range samples should clamp, got %v", values)
	}
}

func TestParseSamples(t *testing.T) {
	floats, err := ParseSamples(json.RawMessage(`[0.5,-0.5]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(floats) != 4 {
		t.Fatalf("length = %d", len(floats))
	}

	base64Form, err := ParseSamples(json.RawMessage(`"AAAAAA=="`)) // four zero bytes
	if err != nil {
		t.Fatal(err)
	}
	if len(base64Form) != 4 {
		t.Fatalf("base64 form length = %d", len(base64Form))
	}

	if _, err := ParseSamples(json.RawMessage(`null`)); err == nil {
		t.Fatal("expected an error for no samples")
	}
	if _, err := ParseSamples(json.RawMessage(`"AA=="`)); err == nil {
		t.Fatal("expected an error for a partial sample")
	}
}

func TestDuration(t *testing.T) {
	if got := Duration(make([]byte, 32000), 16000); got != 1 {
		t.Fatalf("duration = %v", got)
	}
}
