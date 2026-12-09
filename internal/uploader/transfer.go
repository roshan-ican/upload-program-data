package uploader

import (
	"context"
	"errors"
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
	return errors.New("not implemented")
}

func exchangeFrame(port serialport.Port, cmd byte, payload []byte, timeout time.Duration) (byte, error) {
	// Subgoal 1: Encode (cmd, payload) into wire bytes using protocol.EncodeFrame.
	res, err := protocol.EncodeFrame(cmd, payload)
	if err != nil {
		return 0, err
	}
	// Subgoal 2: Write the encoded bytes to port.
	if _, err := port.Write(res); err != nil {
		return 0, err
	}
	// Subgoal 3: Read the reply frame with protocol.ReadFrame(port, timeout) and return resp.Cmd.
	resp, err := protocol.ReadFrame(port, timeout)
	if err != nil {
		return 0, err
	}
	return resp.Cmd, nil
}

func sendDataWithRetry(ctx context.Context, port serialport.Port, seq uint16, chunk []byte) error {
	// Subgoal 1: Pack (seq, chunk) using protocol.EncodeDataPayload.
	// Subgoal 2: Loop attempt from 0 to protocol.MaxDataRetries (inclusive), checking ctx.Err() first.
	// Subgoal 3: Call exchangeFrame(port, protocol.CmdData, payload, protocol.DataTimeout).
	//            Return nil immediately on CmdAck.
	// Subgoal 4: Retry only on protocol.ErrTimeout, protocol.ErrBadCRC, or CmdNack;
	//            return any other error (like cable unplug) immediately; if retries run out, return an error.
	return errors.New("not implemented")
}
