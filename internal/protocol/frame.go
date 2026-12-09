package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	Sync0 byte = 0xAA
	Sync1 byte = 0x55

	CmdPing  byte = 0x01
	CmdStart byte = 0x02
	CmdData  byte = 0x03
	CmdEnd   byte = 0x04
	CmdAck   byte = 0x06
	CmdNack  byte = 0x15

	MaxChunkSize    = 512
	MaxPayloadSize  = 2 + MaxChunkSize
	MaxFirmwareSize = 12 * 1024 * 1024 // 12 MB hard limit

	HandshakeCmd     = "TCU\n"
	HandshakeAck     = "TCU_OK"
	HandshakeTimeout = 250 * time.Millisecond

	PingTimeout    = 250 * time.Millisecond
	StartTimeout   = 8 * time.Second
	DataTimeout    = 500 * time.Millisecond
	EndTimeout     = 3 * time.Second
	MaxDataRetries = 3
)

var (
	ErrTimeout         = errors.New("protocol: read timeout")
	ErrBadCRC          = errors.New("protocol: CRC mismatch")
	ErrPayloadTooLarge = errors.New("protocol: payload exceeds maximum size")
	ErrInvalidPayload  = errors.New("protocol: invalid payload length")
	ErrFileTooLarge    = errors.New("protocol: firmware exceeds 12 MB maximum size")
	ErrHandshakeFailed = errors.New("protocol: board did not reply TCU_OK")
)

type Frame struct {
	Cmd     byte
	Payload []byte
}

type FrameReader interface {
	Read(p []byte) (int, error)
	SetReadTimeout(t time.Duration) error
}

type FrameReadWriter interface {
	FrameReader
	Write(p []byte) (int, error)
}

func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func EncodeFrame(cmd byte, payload []byte) ([]byte, error) {
	if len(payload) > MaxPayloadSize {
		return nil, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, len(payload), MaxPayloadSize)
	}
	frame := make([]byte, 2+1+2+len(payload)+2)
	frame[0] = Sync0
	frame[1] = Sync1
	frame[2] = cmd
	binary.LittleEndian.PutUint16(frame[3:5], uint16(len(payload)))
	copy(frame[5:5+len(payload)], payload)

	crc := CRC16(frame[2 : 5+len(payload)])
	binary.LittleEndian.PutUint16(frame[5+len(payload):], crc)
	return frame, nil
}

func EncodeStartPayload(fileSize uint32, fileCRC32 uint32) []byte {
	buf := make([]byte, 8)
	binary.LittleEndian.PutUint32(buf[0:4], fileSize)
	binary.LittleEndian.PutUint32(buf[4:8], fileCRC32)
	return buf
}

func DecodeStartPayload(payload []byte) (fileSize uint32, fileCRC32 uint32, err error) {
	if len(payload) != 8 {
		return 0, 0, fmt.Errorf("%w: START expects 8 bytes, got %d", ErrInvalidPayload, len(payload))
	}
	return binary.LittleEndian.Uint32(payload[0:4]), binary.LittleEndian.Uint32(payload[4:8]), nil
}

func EncodeDataPayload(seq uint16, chunk []byte) ([]byte, error) {
	if len(chunk) > MaxChunkSize {
		return nil, fmt.Errorf("%w: chunk %d > %d", ErrPayloadTooLarge, len(chunk), MaxChunkSize)
	}
	buf := make([]byte, 2+len(chunk))
	binary.LittleEndian.PutUint16(buf[0:2], seq)
	copy(buf[2:], chunk)
	return buf, nil
}

func DecodeDataPayload(payload []byte) (seq uint16, chunk []byte, err error) {
	if len(payload) < 2 || len(payload) > MaxPayloadSize {
		return 0, nil, fmt.Errorf("%w: DATA payload size %d out of range", ErrInvalidPayload, len(payload))
	}
	return binary.LittleEndian.Uint16(payload[0:2]), payload[2:], nil
}

func ReadFrame(r FrameReader, timeout time.Duration) (Frame, error) {
	deadline := time.Now().Add(timeout)

	var b [1]byte
	sawSync0 := false
	for {
		if err := readExact(r, b[:], deadline); err != nil {
			return Frame{}, err
		}
		if b[0] == Sync0 {
			sawSync0 = true
			continue
		}
		if sawSync0 && b[0] == Sync1 {
			break
		}
		sawSync0 = false
	}

	var hdr [3]byte
	if err := readExact(r, hdr[:], deadline); err != nil {
		return Frame{}, err
	}

	cmd := hdr[0]
	payloadLen := int(binary.LittleEndian.Uint16(hdr[1:3]))
	if payloadLen > MaxPayloadSize {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrPayloadTooLarge, payloadLen, MaxPayloadSize)
	}

	body := make([]byte, 3+payloadLen+2)
	copy(body[0:3], hdr[:])
	if err := readExact(r, body[3:], deadline); err != nil {
		return Frame{}, err
	}

	if err := verifyCRC(body, payloadLen); err != nil {
		return Frame{}, err
	}

	var payload []byte
	if payloadLen > 0 {
		payload = body[3 : 3+payloadLen]
	}
	return Frame{Cmd: cmd, Payload: payload}, nil
}

func verifyCRC(body []byte, payloadLen int) error {
	wantCRC := binary.LittleEndian.Uint16(body[3+payloadLen:])
	gotCRC := CRC16(body[:3+payloadLen])
	if gotCRC != wantCRC {
		return fmt.Errorf("%w: got 0x%04X, want 0x%04X", ErrBadCRC, gotCRC, wantCRC)
	}
	return nil
}

func readExact(r FrameReader, dst []byte, deadline time.Time) error {
	for offset := 0; offset < len(dst); {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return ErrTimeout
		}
		if err := r.SetReadTimeout(remaining); err != nil {
			return err
		}
		n, err := r.Read(dst[offset:])
		offset += n
		if err != nil {
			return err
		}
	}
	return nil
}

// ProbeTCU sends "TCU\n" and waits until the board replies with "TCU_OK" before timeout.
func ProbeTCU(rw FrameReadWriter, timeout time.Duration) error {
	if _, err := rw.Write([]byte(HandshakeCmd)); err != nil {
		return err
	}

	deadline := time.Now().Add(timeout)
	var lineBuf []byte
	var b [1]byte

	for {
		if err := readExact(rw, b[:], deadline); err != nil {
			if len(lineBuf) > 0 && strings.TrimSpace(string(lineBuf)) == HandshakeAck {
				return nil
			}
			return err
		}

		if b[0] == '\n' {
			line := strings.TrimSpace(string(lineBuf))
			lineBuf = lineBuf[:0]
			if line == HandshakeAck {
				return nil
			}
			continue
		}

		if len(lineBuf) < 64 {
			lineBuf = append(lineBuf, b[0])
		}
		if strings.TrimSpace(string(lineBuf)) == HandshakeAck {
			return nil
		}
	}
}
