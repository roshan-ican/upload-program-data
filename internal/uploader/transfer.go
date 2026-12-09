package uploader

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"time"

	"smbd-uploader/internal/protocol"
	"smbd-uploader/internal/serialport"
)

type ProgressFunc func(bytesSent, totalBytes int)
type LogFunc func(level, format string, args ...any)

func FlashFirmware(
	ctx context.Context,
	port serialport.Port,
	firmware []byte,
	onProgress ProgressFunc,
	logf LogFunc,
) error {
	if err := ValidateFirmwareBytes(firmware); err != nil {
		return err
	}

	log := func(level, format string, args ...any) {
		if logf != nil {
			logf(level, format, args...)
		}
	}

	total := len(firmware)
	fileCRC := crc32.ChecksumIEEE(firmware)
	log("info", "Sending START (%d bytes, CRC32=0x%08X)...", total, fileCRC)

	startPayload := protocol.EncodeStartPayload(uint32(total), fileCRC)
	if err := sendExpectAck(port, protocol.CmdStart, startPayload, protocol.StartTimeout); err != nil {
		return fmt.Errorf("START failed: %w", err)
	}

	var seq uint16
	for offset := 0; offset < total; offset += protocol.MaxChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := min(offset+protocol.MaxChunkSize, total)
		chunk := firmware[offset:end]

		if err := sendDataWithRetry(ctx, port, seq, chunk); err != nil {
			return fmt.Errorf("DATA seq %d failed: %w", seq, err)
		}

		if onProgress != nil {
			onProgress(end, total)
		}
		seq++
	}

	log("info", "Sending END (verifying full CRC32)...")
	if err := sendExpectAck(port, protocol.CmdEnd, nil, protocol.EndTimeout); err != nil {
		return fmt.Errorf("END failed: %w", err)
	}

	log("ok", "Upload verified (%d bytes, CRC32=0x%08X). Board blinking & rebooting.", total, fileCRC)
	return nil
}

func sendDataWithRetry(ctx context.Context, port serialport.Port, seq uint16, chunk []byte) error {
	payload, err := protocol.EncodeDataPayload(seq, chunk)
	if err != nil {
		return err
	}

	var lastErr error
	for attempt := 0; attempt <= protocol.MaxDataRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		cmd, err := exchangeFrame(port, protocol.CmdData, payload, protocol.DataTimeout)
		if err == nil && cmd == protocol.CmdAck {
			return nil
		}

		if err != nil {
			if !errors.Is(err, protocol.ErrTimeout) && !errors.Is(err, protocol.ErrBadCRC) {
				return err
			}
			lastErr = err
		} else if cmd == protocol.CmdNack {
			lastErr = errors.New("board replied NACK")
		} else {
			return fmt.Errorf("unexpected reply 0x%02X", cmd)
		}
	}
	return fmt.Errorf("exhausted %d retries: %w", protocol.MaxDataRetries, lastErr)
}

func sendExpectAck(port serialport.Port, cmd byte, payload []byte, timeout time.Duration) error {
	reply, err := exchangeFrame(port, cmd, payload, timeout)
	if err != nil {
		return err
	}
	if reply != protocol.CmdAck {
		return fmt.Errorf("expected ACK (0x06), got 0x%02X", reply)
	}
	return nil
}

func exchangeFrame(port serialport.Port, cmd byte, payload []byte, timeout time.Duration) (byte, error) {
	res, err := protocol.EncodeFrame(cmd, payload)
	if err != nil {
		return 0, err
	}
	if _, err := port.Write(res); err != nil {
		return 0, err
	}
	resp, err := protocol.ReadFrame(port, timeout)
	if err != nil {
		return 0, err
	}
	return resp.Cmd, nil
}
