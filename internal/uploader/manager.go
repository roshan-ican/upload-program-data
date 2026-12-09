package uploader

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"smbd-uploader/internal/protocol"
	"smbd-uploader/internal/serialport"
)

type flashReq struct {
	ctx      context.Context
	fileName string
	firmware []byte
	reply    chan error
}

type settingsReq struct {
	settings Settings
	reply    chan struct{}
}

// Manager is the single-owner state machine for the USB-serial lifecycle:
// Disconnected (1s USB-COM scan + one-shot TCU\n -> TCU_OK) -> Connected (waits quietly for upload,
// detecting USB unplug via port enumeration) -> Uploading (stop-and-wait transfer) -> Done / Error.
type Manager struct {
	opener serialport.Opener
	hooks  Hooks

	scanInterval      time.Duration
	heartbeatInterval time.Duration

	flashCh    chan flashReq
	settingsCh chan settingsReq
	stopCh     chan struct{}
	doneCh     chan struct{}

	startOnce sync.Once
	stopOnce  sync.Once

	mu       sync.RWMutex
	status   Status
	settings Settings

	// Strictly owned by run() goroutine.
	activePort     serialport.Port
	activePortName string
	activeBaud     int
}

func NewManager(opener serialport.Opener, hooks Hooks) *Manager {
	return &Manager{
		opener:            opener,
		hooks:             hooks,
		scanInterval:      1 * time.Second,
		heartbeatInterval: 1 * time.Second,
		flashCh:           make(chan flashReq),
		settingsCh:        make(chan settingsReq),
		stopCh:            make(chan struct{}),
		doneCh:            make(chan struct{}),
		settings: Settings{
			BaudRate: serialport.DefaultBaudRate,
		},
		status: Status{
			State:    StateDisconnected,
			BaudRate: serialport.DefaultBaudRate,
			Message:  "Waiting for SMBD PCB on USB...",
		},
	}
}

func (m *Manager) Start(ctx context.Context) {
	m.startOnce.Do(func() {
		go m.run(ctx)
	})
}

func (m *Manager) Stop() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	<-m.doneCh
}

func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

func (m *Manager) Settings() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings
}

func (m *Manager) UpdateSettings(s Settings) {
	if s.BaudRate <= 0 {
		s.BaudRate = serialport.DefaultBaudRate
	}
	req := settingsReq{
		settings: s,
		reply:    make(chan struct{}),
	}
	select {
	case m.settingsCh <- req:
		<-req.reply
	case <-m.doneCh:
	}
}

func (m *Manager) Flash(ctx context.Context, fileName string, firmware []byte) error {
	if err := ValidateFirmwareBytes(firmware); err != nil {
		return err
	}
	req := flashReq{
		ctx:      ctx,
		fileName: fileName,
		firmware: firmware,
		reply:    make(chan error, 1),
	}
	select {
	case m.flashCh <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-m.doneCh:
		return ErrNotConnected
	}

	select {
	case err := <-req.reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) run(ctx context.Context) {
	defer close(m.doneCh)
	defer m.closeActivePort()

	// Probe immediately on startup rather than waiting a full 1s tick.
	m.scanAndConnect()

	ticker := time.NewTicker(m.scanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return

		case req := <-m.settingsCh:
			m.mu.Lock()
			m.settings = req.settings
			m.mu.Unlock()

			m.closeActivePort()
			m.setStatus(Status{
				State:    StateDisconnected,
				BaudRate: req.settings.BaudRate,
				Message:  "Settings updated — scanning for SMBD PCB...",
			})
			m.logf("info", "Settings updated (port=%s, baud=%d 8N1)", portLabel(req.settings.PortOverride), req.settings.BaudRate)
			close(req.reply)
			m.scanAndConnect()

		case req := <-m.flashCh:
			m.handleFlash(req)

		case <-ticker.C:
			if m.activePort == nil {
				m.scanAndConnect()
			} else {
				m.checkHeartbeat()
			}
		}
	}
}

func (m *Manager) scanAndConnect() {
	cfg := m.Settings()
	var candidates []string

	if cfg.PortOverride != "" {
		candidates = []string{serialport.DisplayName(cfg.PortOverride)}
	} else {
		ports, err := m.opener.ListUSBPorts()
		if err != nil {
			m.logf("warn", "USB port scan failed: %v", err)
			return
		}
		for _, p := range ports {
			candidates = append(candidates, p.Name)
		}
	}

	for _, name := range candidates {
		port, err := m.probeCandidate(name, cfg.BaudRate)
		if err != nil {
			continue
		}
		m.activePort = port
		m.activePortName = name
		m.activeBaud = cfg.BaudRate
		m.logf("ok", "Connected on %s @ %d 8N1 (TX: TCU\\n -> RX: TCU_OK)", name, cfg.BaudRate)
		m.setStatus(Status{
			State:    StateConnected,
			PortName: name,
			BaudRate: cfg.BaudRate,
			Message:  "Connected (TCU_OK) — ready to upload",
		})
		return
	}
}

func (m *Manager) checkHeartbeat() {
	if m.activePort == nil {
		return
	}
	if !m.isPortStillPresent(m.activePortName) {
		lostPort := m.activePortName
		m.logf("warn", "USB board unplugged from %s — closing port", lostPort)
		m.closeActivePort()
		m.setStatus(Status{
			State:    StateDisconnected,
			BaudRate: m.Settings().BaudRate,
			Message:  "SMBD PCB disconnected — waiting for USB...",
		})
	}
}

func (m *Manager) isPortStillPresent(portName string) bool {
	ports, err := m.opener.ListUSBPorts()
	if err != nil {
		return true
	}
	want := serialport.DisplayName(portName)
	for _, p := range ports {
		if serialport.DisplayName(p.Name) == want {
			return true
		}
	}
	return false
}

func (m *Manager) handleFlash(req flashReq) {
	if m.activePort == nil {
		req.reply <- ErrNotConnected
		return
	}

	total := len(req.firmware)
	startedAt := time.Now()
	var lastEmit time.Time

	m.setStatus(Status{
		State:      StateUploading,
		PortName:   m.activePortName,
		BaudRate:   m.activeBaud,
		Progress:   0,
		BytesSent:  0,
		TotalBytes: total,
		FileName:   req.fileName,
		Message:    fmt.Sprintf("Uploading %s...", req.fileName),
	})

	_ = m.activePort.ResetInputBuffer()

	err := FlashFirmware(req.ctx, m.activePort, req.firmware, func(sent, totalBytes int) {
		now := time.Now()
		if sent < totalBytes && now.Sub(lastEmit) < 40*time.Millisecond {
			return
		}
		lastEmit = now

		elapsed := now.Sub(startedAt).Seconds()
		speedKBps := 0.0
		if elapsed > 0 {
			speedKBps = (float64(sent) / 1024.0) / elapsed
		}

		m.setStatus(Status{
			State:      StateUploading,
			PortName:   m.activePortName,
			BaudRate:   m.activeBaud,
			Progress:   float64(sent) * 100.0 / float64(totalBytes),
			BytesSent:  sent,
			TotalBytes: totalBytes,
			SpeedKBps:  speedKBps,
			FileName:   req.fileName,
			Message:    fmt.Sprintf("Uploading %s (%d%%)...", req.fileName, sent*100/totalBytes),
		})
	}, m.logf)

	if err != nil {
		m.logf("error", "Flash failed: %v", err)
		// If the failure was an I/O disconnect error, close the broken handle immediately.
		if !errors.Is(err, protocol.ErrTimeout) && !errors.Is(err, protocol.ErrBadCRC) {
			if !m.isPortStillPresent(m.activePortName) {
				m.closeActivePort()
			}
		}

		m.setStatus(Status{
			State:        StateError,
			PortName:     m.activePortName,
			BaudRate:     m.activeBaud,
			FileName:     req.fileName,
			TotalBytes:   total,
			Message:      fmt.Sprintf("Upload failed: %v", err),
			RecoveryHint: ResetRecoveryHint,
		})
		req.reply <- err
		return
	}

	elapsed := time.Since(startedAt).Seconds()
	speedKBps := 0.0
	if elapsed > 0 {
		speedKBps = (float64(total) / 1024.0) / elapsed
	}

	m.setStatus(Status{
		State:      StateDone,
		PortName:   m.activePortName,
		BaudRate:   m.activeBaud,
		Progress:   100,
		BytesSent:  total,
		TotalBytes: total,
		SpeedKBps:  speedKBps,
		FileName:   req.fileName,
		Message:    "Uploaded & verified — SMBD PCB blinking & rebooting",
	})
	req.reply <- nil
}

func (m *Manager) probePortTCU(port serialport.Port) error {
	_ = port.ResetInputBuffer()
	return protocol.ProbeTCU(port, protocol.HandshakeTimeout)
}

func (m *Manager) probeCandidate(portName string, baudRate int) (serialport.Port, error) {
	port, err := m.opener.Open(portName, baudRate)
	if err != nil {
		return nil, err
	}
	if err := m.probePortTCU(port); err != nil {
		_ = port.Close()
		return nil, err
	}
	return port, nil
}

func (m *Manager) closeActivePort() {
	if m.activePort != nil {
		_ = m.activePort.Close()
		m.activePort = nil
	}
	m.activePortName = ""
}

func (m *Manager) setStatus(next Status) {
	m.mu.Lock()
	m.status = next
	m.mu.Unlock()
	if m.hooks.OnStatus != nil {
		m.hooks.OnStatus(next)
	}
}

func (m *Manager) logf(level, format string, args ...any) {
	if m.hooks.OnLog == nil {
		return
	}
	m.hooks.OnLog(LogEntry{
		Timestamp: time.Now().Format("15:04:05"),
		Level:     level,
		Message:   fmt.Sprintf(format, args...),
	})
}

func portLabel(override string) string {
	if override == "" {
		return "auto-USB"
	}
	return override
}
