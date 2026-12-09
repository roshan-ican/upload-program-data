package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

type fakeFrameReader struct {
	buf     []byte
	timeout time.Duration
}

func (f *fakeFrameReader) SetReadTimeout(t time.Duration) error {
	f.timeout = t
	return nil
}

func (f *fakeFrameReader) Read(p []byte) (int, error) {
	if len(f.buf) == 0 {
		if f.timeout > 0 {
			time.Sleep(min(f.timeout, 10*time.Millisecond))
		}
		return 0, nil
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	return n, nil
}

func TestCRC16_StandardVectors(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want uint16
	}{
		{name: "empty", in: nil, want: 0xFFFF},
		{name: "check_123456789", in: []byte("123456789"), want: 0x29B1},
		{name: "ping_body", in: []byte{CmdPing, 0x00, 0x00}, want: 0xFBAC},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CRC16(tc.in)
			if got != tc.want {
				t.Fatalf("CRC16(%x) = 0x%04X, want 0x%04X", tc.in, got, tc.want)
			}
		})
	}
}

func TestEncodeFrame_PingLayout(t *testing.T) {
	raw, err := EncodeFrame(CmdPing, nil)
	if err != nil {
		t.Fatalf("EncodeFrame(PING) unexpected error: %v", err)
	}

	want := []byte{Sync0, Sync1, CmdPing, 0x00, 0x00, 0xAC, 0xFB}
	if !bytes.Equal(raw, want) {
		t.Fatalf("EncodeFrame(PING) = %X, want %X", raw, want)
	}
}

func TestEncodeFrame_MaxPayloadAllowed(t *testing.T) {
	fullDataPayload := make([]byte, MaxPayloadSize) // 2B seq + 512B chunk = 514B
	raw, err := EncodeFrame(CmdData, fullDataPayload)
	if err != nil {
		t.Fatalf("EncodeFrame(514B) unexpected error: %v", err)
	}
	if len(raw) != 7+MaxPayloadSize {
		t.Fatalf("frame length = %d, want %d", len(raw), 7+MaxPayloadSize)
	}
}

func TestEncodeFrame_PayloadTooLarge(t *testing.T) {
	oversized := make([]byte, MaxPayloadSize+1)
	_, err := EncodeFrame(CmdData, oversized)
	if !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("EncodeFrame(oversized) err = %v, want %v", err, ErrPayloadTooLarge)
	}
}

func TestPayloadHelpers(t *testing.T) {
	startBytes := EncodeStartPayload(4096, 0xDEADBEEF)
	size, crcSum, err := DecodeStartPayload(startBytes)
	if err != nil || size != 4096 || crcSum != 0xDEADBEEF {
		t.Fatalf("DecodeStartPayload = (%d, 0x%X, %v), want (4096, 0xDEADBEEF, nil)", size, crcSum, err)
	}

	chunk := []byte{0x01, 0x02, 0x03}
	dataBytes, err := EncodeDataPayload(7, chunk)
	if err != nil {
		t.Fatalf("EncodeDataPayload failed: %v", err)
	}
	seq, gotChunk, err := DecodeDataPayload(dataBytes)
	if err != nil || seq != 7 || !bytes.Equal(gotChunk, chunk) {
		t.Fatalf("DecodeDataPayload = (%d, %X, %v), want (7, %X, nil)", seq, gotChunk, err, chunk)
	}
}

func TestReadFrame_RoundTrip(t *testing.T) {
	payload := EncodeStartPayload(4096, 0xDEADBEEF)
	wire, err := EncodeFrame(CmdStart, payload)
	if err != nil {
		t.Fatalf("EncodeFrame failed: %v", err)
	}

	r := &fakeFrameReader{buf: wire}
	got, err := ReadFrame(r, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("ReadFrame failed: %v", err)
	}
	if got.Cmd != CmdStart || !bytes.Equal(got.Payload, payload) {
		t.Fatalf("got {Cmd:0x%02X, Payload:%X}, want {Cmd:0x%02X, Payload:%X}", got.Cmd, got.Payload, CmdStart, payload)
	}
}

func TestReadFrame_ResyncsAfterLeadingNoise(t *testing.T) {
	wire, err := EncodeFrame(CmdAck, nil)
	if err != nil {
		t.Fatalf("EncodeFrame failed: %v", err)
	}

	// False 0xAA + non-0x55, then double 0xAA right before 0x55.
	noisy := append([]byte{0x00, 0xFF, Sync0, 0x12, Sync0}, wire...)
	r := &fakeFrameReader{buf: noisy}

	got, err := ReadFrame(r, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("ReadFrame with noise failed: %v", err)
	}
	if got.Cmd != CmdAck || len(got.Payload) != 0 {
		t.Fatalf("got {Cmd:0x%02X, Len:%d}, want ACK with empty payload", got.Cmd, len(got.Payload))
	}
}

func TestReadFrame_RejectsBadCRC(t *testing.T) {
	wire, err := EncodeFrame(CmdData, []byte{0x01, 0x00, 0xCA, 0xFE})
	if err != nil {
		t.Fatalf("EncodeFrame failed: %v", err)
	}
	wire[len(wire)-1] ^= 0x01

	r := &fakeFrameReader{buf: wire}
	_, err = ReadFrame(r, 200*time.Millisecond)
	if !errors.Is(err, ErrBadCRC) {
		t.Fatalf("ReadFrame(corrupt) err = %v, want %v", err, ErrBadCRC)
	}
}

func TestReadFrame_RejectsOversizedHeaderLength(t *testing.T) {
	bad := []byte{Sync0, Sync1, CmdData, 0, 0}
	binary.LittleEndian.PutUint16(bad[3:5], MaxPayloadSize+10)

	r := &fakeFrameReader{buf: bad}
	_, err := ReadFrame(r, 200*time.Millisecond)
	if !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("ReadFrame(oversized len) err = %v, want %v", err, ErrPayloadTooLarge)
	}
}

func TestReadFrame_TimesOutWhenSilent(t *testing.T) {
	r := &fakeFrameReader{}
	start := time.Now()
	_, err := ReadFrame(r, 60*time.Millisecond)
	elapsed := time.Since(start)

	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("ReadFrame(silent) err = %v, want %v", err, ErrTimeout)
	}
	if elapsed < 40*time.Millisecond {
		t.Fatalf("ReadFrame timed out too early: %v", elapsed)
	}
}

type fakeReadWriter struct {
	fakeFrameReader
	written []byte
}

func (f *fakeReadWriter) Write(p []byte) (int, error) {
	f.written = append(f.written, p...)
	return len(p), nil
}

func TestProbeTCU_SuccessWithLeadingNoise(t *testing.T) {
	rw := &fakeReadWriter{
		fakeFrameReader: fakeFrameReader{
			buf: []byte("BOOT v1.0\r\nTCU_OK\r\n"),
		},
	}
	if err := ProbeTCU(rw, 150*time.Millisecond); err != nil {
		t.Fatalf("ProbeTCU unexpected error: %v", err)
	}
	if string(rw.written) != HandshakeCmd {
		t.Fatalf("wrote %q, want %q", string(rw.written), HandshakeCmd)
	}
}

func TestProbeTCU_TimesOutWhenSilent(t *testing.T) {
	rw := &fakeReadWriter{}
	err := ProbeTCU(rw, 50*time.Millisecond)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("ProbeTCU(silent) err = %v, want %v", err, ErrTimeout)
	}
}
