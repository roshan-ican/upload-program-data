package serialport

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
)

const (
	DefaultBaudRate    = 115200
	DefaultReadTimeout = 250 * time.Millisecond
)

type PortInfo struct {
	Name         string `json:"name"`
	VID          string `json:"vid"`
	PID          string `json:"pid"`
	SerialNumber string `json:"serialNumber"`
	Product      string `json:"product"`
	IsUSB        bool   `json:"isUSB"`
}

type Port interface {
	io.ReadWriteCloser
	SetReadTimeout(t time.Duration) error
	ResetInputBuffer() error
	ResetOutputBuffer() error
}

type Opener interface {
	ListUSBPorts() ([]PortInfo, error)
	Open(portName string, baudRate int) (Port, error)
}

type WindowsOpener struct{}

func (WindowsOpener) ListUSBPorts() ([]PortInfo, error) {
	detailed, err := enumerator.GetDetailedPortsList()
	if err != nil {
		return nil, fmt.Errorf("enumerate serial ports: %w", err)
	}

	ports := make([]PortInfo, 0, len(detailed))
	for _, p := range detailed {
		if !p.IsUSB {
			continue
		}
		ports = append(ports, PortInfo{
			Name:         DisplayName(p.Name),
			VID:          p.VID,
			PID:          p.PID,
			SerialNumber: p.SerialNumber,
			Product:      p.Product,
			IsUSB:        p.IsUSB,
		})
	}

	sort.Slice(ports, func(i, j int) bool {
		return ports[i].Name < ports[j].Name
	})
	return ports, nil
}

func (WindowsOpener) Open(portName string, baudRate int) (Port, error) {
	if baudRate <= 0 {
		baudRate = DefaultBaudRate
	}
	cleanName := strings.TrimSpace(portName)
	if cleanName == "" {
		return nil, fmt.Errorf("empty serial port name")
	}

	mode := &serial.Mode{
		BaudRate: baudRate,
		DataBits: 8,
		Parity:   serial.NoParity,
		StopBits: serial.OneStopBit,
	}

	raw, err := serial.Open(NormalizeDevicePath(cleanName), mode)
	if err != nil {
		return nil, fmt.Errorf("open %s at %d 8N1: %w", DisplayName(cleanName),
			baudRate, err)
	}

	if err := raw.SetReadTimeout(DefaultReadTimeout); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("set read timeout on %s: %w",
			DisplayName(cleanName), err)
	}

	_ = raw.ResetInputBuffer()
	_ = raw.ResetOutputBuffer()

	return &safePort{inner: raw}, nil
}

func NormalizeDevicePath(portName string) string {
	name := strings.TrimSpace(portName)
	upper := strings.ToUpper(name)
	if strings.HasPrefix(upper, `\\.\`) {
		return upper
	}
	if strings.HasPrefix(upper, "COM") {
		return `\\.\` + upper
	}
	return name
}

func DisplayName(portName string) string {
	name := strings.TrimSpace(portName)
	return strings.TrimPrefix(name, `\\.\`)
}

type safePort struct {
	inner     Port
	closeOnce sync.Once
	closeErr  error
}

func (s *safePort) Read(p []byte) (int, error) { return s.inner.Read(p) }
func (s *safePort) Write(p []byte) (int, error) {
	return s.inner.Write(p)
}
func (s *safePort) SetReadTimeout(t time.Duration) error { return s.inner.SetReadTimeout(t) }
func (s *safePort) ResetInputBuffer() error              { return s.inner.ResetInputBuffer() }
func (s *safePort) ResetOutputBuffer() error             { return s.inner.ResetOutputBuffer() }
 func (s *safePort) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = s.inner.Close()
	})
	return s.closeErr
}
