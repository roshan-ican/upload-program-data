package uploader

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"smbd-uploader/internal/mockboot"
	"smbd-uploader/internal/protocol"
)

func waitForState(t *testing.T, m *Manager, want State, timeout time.Duration) Status {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := m.Status()
		if st.State == want {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for state %q (current: %+v)", want, m.Status())
	return Status{}
}

func TestManager_AutoConnectFlashAndUnplug(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM15", mockboot.Faults{})
	mgr := NewManager(board, Hooks{})
	mgr.scanInterval = 30 * time.Millisecond
	mgr.heartbeatInterval = 30 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mgr.Start(ctx)
	defer mgr.Stop()

	// 1. Auto-detect USB COM port and TCU\n -> TCU_OK -> Connected
	st := waitForState(t, mgr, StateConnected, 1*time.Second)
	if st.PortName != "MOCK-COM15" {
		t.Fatalf("connected port = %q, want MOCK-COM15", st.PortName)
	}

	// 2. Flash firmware -> Done and verified byte-for-byte
	fw := sampleFirmware(2048)
	if err := mgr.Flash(ctx, "firmware.bin", fw); err != nil {
		t.Fatalf("Manager.Flash failed: %v", err)
	}
	st = waitForState(t, mgr, StateDone, 1*time.Second)
	if st.Progress != 100 {
		t.Fatalf("Done progress = %v, want 100", st.Progress)
	}
	imgs := board.FlashedImages()
	if len(imgs) != 1 || !bytes.Equal(imgs[0], fw) {
		t.Fatalf("flashed image mismatch")
	}

	// 3. Unplug board -> USB enumeration detects unplug -> Disconnected cleanly
	board.SetPlugged(false)
	waitForState(t, mgr, StateDisconnected, 1*time.Second)
}

func TestManager_SendsTCUOnlyOnceWhileConnected(t *testing.T) {
	board := mockboot.NewBoard("MOCK-COM16", mockboot.Faults{})
	mgr := NewManager(board, Hooks{})
	mgr.scanInterval = 25 * time.Millisecond
	mgr.heartbeatInterval = 25 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mgr.Start(ctx)
	defer mgr.Stop()

	waitForState(t, mgr, StateConnected, 1*time.Second)

	// Wait across several heartbeat ticks and ensure TCU\n is NOT spammed again.
	time.Sleep(150 * time.Millisecond)

	if got := board.TCUCount(); got != 1 {
		t.Fatalf("TCU handshake sent %d times while connected, want exactly 1", got)
	}
}

func TestValidateFirmwareBytes_Enforces12MBMax(t *testing.T) {
	if err := ValidateFirmwareBytes(nil); !errors.Is(err, ErrEmptyFirmware) {
		t.Fatalf("empty err = %v, want ErrEmptyFirmware", err)
	}

	exact12MB := make([]byte, protocol.MaxFirmwareSize)
	if err := ValidateFirmwareBytes(exact12MB); err != nil {
		t.Fatalf("12MB exact should be allowed, got %v", err)
	}

	over12MB := make([]byte, protocol.MaxFirmwareSize+1)
	if err := ValidateFirmwareBytes(over12MB); !errors.Is(err, protocol.ErrFileTooLarge) {
		t.Fatalf("over-12MB err = %v, want ErrFileTooLarge", err)
	}
}

func TestIsAllowedFirmwareFile(t *testing.T) {
	allowed := []string{"app.bin", "APP.BIN", "boot.hex", "image.elf", "update.fw", "board.uf2", "rom.img", "fw.dfu"}
	for _, f := range allowed {
		if !IsAllowedFirmwareFile(f) {
			t.Fatalf("%q should be allowed", f)
		}
	}

	rejected := []string{"notes.txt", "firmware.exe", "photo.png", "archive.zip"}
	for _, f := range rejected {
		if IsAllowedFirmwareFile(f) {
			t.Fatalf("%q should be rejected", f)
		}
	}
}
