package mockboot

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sync"
	"time"

	"smbd-uploader/internal/protocol"
	"smbd-uploader/internal/serialport"
)

// Faults lets tests inject deterministic protocol errors into the mock SMBD bootloader.
type Faults struct {
	IgnorePings    bool
	EraseDelay     time.Duration
	NackSeqOnce    map[uint16]int
	DropSeqOnce    map[uint16]int
	ForceBadEndCRC bool
}

// Board simulates the SMBD PCB base bootloader over an in-memory serial link.
// It supports both the TCU\n -> TCU_OK text handshake and the framed binary transfer protocol.
type Board struct {
	mu       sync.Mutex
	portName string
	plugged  bool
	faults   Faults

	receivedSize  uint32
	receivedCRC32 uint32
	flashBuf      []byte
	expectedSeq   uint16
	flashedImages [][]byte
	tcuCount      int

	activePort *memPort
	stopCh     chan struct{}
}

func NewBoard(portName string, faults Faults) *Board {
	if portName == "" {
		portName = "MOCK-COM9"
	}
	return &Board{
		portName: portName,
		plugged:  true,
		faults:   faults,
	}
}

func (b *Board) SetPlugged(plugged bool) {
	b.mu.Lock()
	b.plugged = plugged
	port := b.activePort
	b.mu.Unlock()

	if !plugged && port != nil {
		_ = port.Close()
	}
}

func (b *Board) FlashedImages() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([][]byte, len(b.flashedImages))
	for i, img := range b.flashedImages {
		cp := make([]byte, len(img))
		copy(cp, img)
		out[i] = cp
	}
	return out
}

func (b *Board) TCUCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tcuCount
}

func (b *Board) ListUSBPorts() ([]serialport.PortInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.plugged {
		return nil, nil
	}
	return []serialport.PortInfo{{
		Name:         b.portName,
		VID:          "1209",
		PID:          "5DBD",
		SerialNumber: "SMBD-MOCK-001",
		Product:      "SMBD Mock Bootloader",
		IsUSB:        true,
	}}, nil
}

func (b *Board) Open(portName string, _ int) (serialport.Port, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.plugged || serialport.DisplayName(portName) != b.portName {
		return nil, fmt.Errorf("mock port %s not connected", portName)
	}
	if b.activePort != nil {
		_ = b.activePort.Close()
	}

	hostToBoard := newByteQueue()
	boardToHost := newByteQueue()

	hostSide := &memPort{rx: boardToHost, tx: hostToBoard, timeout: serialport.DefaultReadTimeout}
	boardSide := &memPort{rx: hostToBoard, tx: boardToHost, timeout: 50 * time.Millisecond}

	b.activePort = hostSide
	stopCh := make(chan struct{})
	b.stopCh = stopCh

	go b.serve(boardSide, stopCh)
	return hostSide, nil
}

func (b *Board) serve(conn *memPort, stopCh chan struct{}) {
	defer conn.Close()
	var single [1]byte

	for {
		select {
		case <-stopCh:
			return
		default:
		}

		_ = conn.SetReadTimeout(50 * time.Millisecond)
		n, err := conn.Read(single[:])
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}

		switch single[0] {
		case 'T':
			if !b.handleTCUHandshake(conn) {
				return
			}
		case protocol.Sync0:
			if !b.readAndHandleBinaryFrame(conn) {
				return
			}
		}
	}
}

func (b *Board) handleTCUHandshake(conn *memPort) bool {
	// Expect "CU\n" (or "CU\r\n") after leading 'T'.
	deadline := time.Now().Add(150 * time.Millisecond)
	var rest [2]byte
	if err := readAllWithDeadline(conn, rest[:], deadline); err != nil {
		return errors.Is(err, protocol.ErrTimeout)
	}
	if rest[0] != 'C' || rest[1] != 'U' {
		return true
	}

	// Consume trailing \r / \n if present.
	var nl [1]byte
	if err := readAllWithDeadline(conn, nl[:], deadline); err == nil && nl[0] == '\r' {
		_ = readAllWithDeadline(conn, nl[:], deadline)
	}

	b.mu.Lock()
	plugged := b.plugged
	ignore := b.faults.IgnorePings
	b.tcuCount++
	b.mu.Unlock()
	if !plugged {
		return false
	}
	if ignore {
		return true
	}
	_, _ = conn.Write([]byte(protocol.HandshakeAck + "\n"))
	return true
}

func (b *Board) readAndHandleBinaryFrame(conn *memPort) bool {
	deadline := time.Now().Add(500 * time.Millisecond)
	var sync1 [1]byte
	if err := readAllWithDeadline(conn, sync1[:], deadline); err != nil {
		return errors.Is(err, protocol.ErrTimeout)
	}
	if sync1[0] != protocol.Sync1 {
		return true
	}

	var hdr [3]byte
	if err := readAllWithDeadline(conn, hdr[:], deadline); err != nil {
		return errors.Is(err, protocol.ErrTimeout)
	}
	cmd := hdr[0]
	payloadLen := int(binary.LittleEndian.Uint16(hdr[1:3]))
	if payloadLen > protocol.MaxPayloadSize {
		_ = sendReply(conn, protocol.CmdNack)
		return true
	}

	body := make([]byte, 3+payloadLen+2)
	copy(body[0:3], hdr[:])
	if err := readAllWithDeadline(conn, body[3:], deadline); err != nil {
		return errors.Is(err, protocol.ErrTimeout)
	}

	wantCRC := binary.LittleEndian.Uint16(body[3+payloadLen:])
	if protocol.CRC16(body[:3+payloadLen]) != wantCRC {
		_ = sendReply(conn, protocol.CmdNack)
		return true
	}

	var payload []byte
	if payloadLen > 0 {
		payload = body[3 : 3+payloadLen]
	}
	return b.handleFrame(conn, protocol.Frame{Cmd: cmd, Payload: payload})
}

func readAllWithDeadline(conn *memPort, dst []byte, deadline time.Time) error {
	for offset := 0; offset < len(dst); {
		rem := time.Until(deadline)
		if rem <= 0 {
			return protocol.ErrTimeout
		}
		_ = conn.SetReadTimeout(rem)
		n, err := conn.Read(dst[offset:])
		offset += n
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *Board) handleFrame(conn *memPort, frame protocol.Frame) bool {
	b.mu.Lock()
	plugged := b.plugged
	b.mu.Unlock()
	if !plugged {
		return false
	}

	switch frame.Cmd {
	case protocol.CmdPing:
		b.mu.Lock()
		ignore := b.faults.IgnorePings
		b.mu.Unlock()
		if ignore {
			return true
		}
		_ = sendReply(conn, protocol.CmdAck)

	case protocol.CmdStart:
		size, crcSum, err := protocol.DecodeStartPayload(frame.Payload)
		if err != nil || size == 0 || size > protocol.MaxFirmwareSize {
			_ = sendReply(conn, protocol.CmdNack)
			return true
		}
		b.mu.Lock()
		delay := b.faults.EraseDelay
		b.receivedSize = size
		b.receivedCRC32 = crcSum
		b.flashBuf = make([]byte, 0, size)
		b.expectedSeq = 0
		b.mu.Unlock()

		if delay > 0 {
			time.Sleep(delay)
		}
		_ = sendReply(conn, protocol.CmdAck)

	case protocol.CmdData:
		seq, chunk, err := protocol.DecodeDataPayload(frame.Payload)
		if err != nil {
			_ = sendReply(conn, protocol.CmdNack)
			return true
		}

		b.mu.Lock()
		if b.faults.DropSeqOnce != nil && b.faults.DropSeqOnce[seq] > 0 {
			b.faults.DropSeqOnce[seq]--
			b.mu.Unlock()
			return true
		}
		if b.faults.NackSeqOnce != nil && b.faults.NackSeqOnce[seq] > 0 {
			b.faults.NackSeqOnce[seq]--
			b.mu.Unlock()
			_ = sendReply(conn, protocol.CmdNack)
			return true
		}

		if seq == b.expectedSeq {
			b.flashBuf = append(b.flashBuf, chunk...)
			b.expectedSeq++
			b.mu.Unlock()
			_ = sendReply(conn, protocol.CmdAck)
			return true
		}
		if seq+1 == b.expectedSeq {
			b.mu.Unlock()
			_ = sendReply(conn, protocol.CmdAck)
			return true
		}
		b.mu.Unlock()
		_ = sendReply(conn, protocol.CmdNack)

	case protocol.CmdEnd:
		b.mu.Lock()
		actualCRC := crc32.ChecksumIEEE(b.flashBuf)
		ok := uint32(len(b.flashBuf)) == b.receivedSize && actualCRC == b.receivedCRC32 && !b.faults.ForceBadEndCRC
		if ok {
			img := make([]byte, len(b.flashBuf))
			copy(img, b.flashBuf)
			b.flashedImages = append(b.flashedImages, img)
		}
		b.mu.Unlock()

		if ok {
			_ = sendReply(conn, protocol.CmdAck)
		} else {
			_ = sendReply(conn, protocol.CmdNack)
		}

	default:
		_ = sendReply(conn, protocol.CmdNack)
	}
	return true
}

func sendReply(conn *memPort, cmd byte) error {
	raw, err := protocol.EncodeFrame(cmd, nil)
	if err != nil {
		return err
	}
	_, err = conn.Write(raw)
	return err
}

type memPort struct {
	rx      *byteQueue
	tx      *byteQueue
	mu      sync.Mutex
	timeout time.Duration
	closed  bool
}

func (m *memPort) Read(p []byte) (int, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0, io.EOF
	}
	timeout := m.timeout
	m.mu.Unlock()
	return m.rx.ReadWithTimeout(p, timeout)
}

func (m *memPort) Write(p []byte) (int, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	m.mu.Unlock()
	return m.tx.Write(p)
}

func (m *memPort) SetReadTimeout(t time.Duration) error {
	m.mu.Lock()
	m.timeout = t
	m.mu.Unlock()
	return nil
}

func (m *memPort) ResetInputBuffer() error  { m.rx.Reset(); return nil }
func (m *memPort) ResetOutputBuffer() error { m.tx.Reset(); return nil }

func (m *memPort) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()
	m.rx.Close()
	m.tx.Close()
	return nil
}

type byteQueue struct {
	mu     sync.Mutex
	buf    []byte
	closed bool
	notify chan struct{}
}

func newByteQueue() *byteQueue {
	return &byteQueue{notify: make(chan struct{}, 1)}
}

func (q *byteQueue) Write(p []byte) (int, error) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	q.buf = append(q.buf, p...)
	q.mu.Unlock()

	select {
	case q.notify <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (q *byteQueue) ReadWithTimeout(p []byte, timeout time.Duration) (int, error) {
	var timer *time.Timer
	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	for {
		q.mu.Lock()
		if len(q.buf) > 0 {
			n := copy(p, q.buf)
			q.buf = q.buf[n:]
			q.mu.Unlock()
			return n, nil
		}
		if q.closed {
			q.mu.Unlock()
			return 0, io.EOF
		}
		q.mu.Unlock()

		select {
		case <-q.notify:
		case <-timeoutCh:
			return 0, nil
		}
	}
}

func (q *byteQueue) Reset() {
	q.mu.Lock()
	q.buf = q.buf[:0]
	q.mu.Unlock()
}

func (q *byteQueue) Close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		select {
		case q.notify <- struct{}{}:
		default:
		}
	}
	q.mu.Unlock()
}
