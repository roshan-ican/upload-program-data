package uploader

import (
	"bytes"
	"context"
	"testing"

	"smbd-uploader/internal/mockboot"
	"smbd-uploader/internal/protocol"
	"smbd-uploader/internal/serialport"
)

func TestExchangeFrame_PingAck(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM12", mockboot.Faults{})
	port, err := board.Open("MOCK-COM12", serialport.DefaultBaudRate)
	if err != nil {
		t.Fatalf("open mock port: %v", err)
	}
	defer port.Close()

	reply, err := exchangeFrame(port, protocol.CmdPing, nil, protocol.PingTimeout)
	if err != nil {
		t.Fatalf("exchangeFrame(PING) error = %v", err)
	}
	if reply != protocol.CmdAck {
		t.Fatalf("reply = 0x%02X, want ACK (0x%02X)", reply, protocol.CmdAck)
	}
}

func TestSendDataWithRetry(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM12", mockboot.Faults{
		NackSeqOnce: map[uint16]int{0: 1},
		DropSeqOnce: map[uint16]int{0: 1},
	})
	port, err := board.Open("MOCK-COM12", serialport.DefaultBaudRate)
	if err != nil {
		t.Fatalf("open mock port: %v", err)
	}
	defer port.Close()

	// Send START first so mockboot expects seq 0
	startPayload := protocol.EncodeStartPayload(4, 0)
	if reply, err := exchangeFrame(port, protocol.CmdStart, startPayload, protocol.StartTimeout); err != nil || reply != protocol.CmdAck {
		t.Fatalf("START failed: reply=0x%02X err=%v", reply, err)
	}

	if err := sendDataWithRetry(context.Background(), port, 0, []byte{1, 2, 3, 4}); err != nil {
		t.Fatalf("sendDataWithRetry failed despite transient faults: %v", err)
	}
}

func sampleFirmware(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 17) & 0xFF)
	}
	return buf
}

func TestFlashFirmware_HappyPath(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM12", mockboot.Faults{})
	port, err := board.Open("MOCK-COM12", serialport.DefaultBaudRate)
	if err != nil {
		t.Fatalf("open mock port: %v", err)
	}
	defer port.Close()

	fw := sampleFirmware(2500) // 5 chunks (4x512 + 452)
	var calls, lastSent, lastTotal int

	err = FlashFirmware(context.Background(), port, fw, func(sent, total int) {
		calls++
		lastSent = sent
		lastTotal = total
	}, nil)
	if err != nil {
		t.Fatalf("FlashFirmware failed: %v", err)
	}

	if calls != 5 || lastSent != len(fw) || lastTotal != len(fw) {
		t.Fatalf("progress = (%d calls, %d/%d), want (5, %d/%d)", calls, lastSent, lastTotal, len(fw), len(fw))
	}

	images := board.FlashedImages()
	if len(images) != 1 || !bytes.Equal(images[0], fw) {
		t.Fatalf("flashed image mismatch")
	}
}

func TestFlashFirmware_RetriesOnNackAndTimeout(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM12", mockboot.Faults{
		NackSeqOnce: map[uint16]int{1: 2},
		DropSeqOnce: map[uint16]int{2: 1},
	})
	port, err := board.Open("MOCK-COM12", serialport.DefaultBaudRate)
	if err != nil {
		t.Fatalf("open mock port: %v", err)
	}
	defer port.Close()

	fw := sampleFirmware(1800)
	if err := FlashFirmware(context.Background(), port, fw, nil, nil); err != nil {
		t.Fatalf("FlashFirmware with transient faults failed: %v", err)
	}

	images := board.FlashedImages()
	if len(images) != 1 || !bytes.Equal(images[0], fw) {
		t.Fatalf("flashed image mismatch after retries")
	}
}

func TestFlashFirmware_FailsAfterExhaustingRetries(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM12", mockboot.Faults{
		NackSeqOnce: map[uint16]int{0: 10},
	})
	port, err := board.Open("MOCK-COM12", serialport.DefaultBaudRate)
	if err != nil {
		t.Fatalf("open mock port: %v", err)
	}
	defer port.Close()

	if err := FlashFirmware(context.Background(), port, sampleFirmware(512), nil, nil); err == nil {
		t.Fatalf("expected error after exhausting retries, got nil")
	}
}

func TestFlashFirmware_FailsOnEndCRCMismatch(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM12", mockboot.Faults{
		ForceBadEndCRC: true,
	})
	port, err := board.Open("MOCK-COM12", serialport.DefaultBaudRate)
	if err != nil {
		t.Fatalf("open mock port: %v", err)
	}
	defer port.Close()

	if err := FlashFirmware(context.Background(), port, sampleFirmware(600), nil, nil); err == nil {
		t.Fatalf("expected END NACK error on CRC mismatch, got nil")
	}
}
