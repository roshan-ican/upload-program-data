package uploader

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"smbd-uploader/internal/protocol"
)

type State string

const (
	StateDisconnected State = "disconnected"
	StateConnected    State = "connected"
	StateUploading    State = "uploading"
	StateDone         State = "done"
	StateError        State = "error"
)

const ResetRecoveryHint = "Press the board's physical Reset button and try flashing again."

var (
	ErrNotConnected  = errors.New("uploader: no SMBD board connected")
	ErrEmptyFirmware = errors.New("uploader: firmware image is empty")
	ErrUnsupported   = errors.New("uploader: unsupported firmware file extension")
)

// AllowedExtensions lists the firmware update file formats accepted by the uploader.
var AllowedExtensions = []string{".bin", ".hex", ".elf", ".fw", ".dfu", ".uf2", ".img"}

func IsAllowedFirmwareFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	for _, allowed := range AllowedExtensions {
		if ext == allowed {
			return true
		}
	}
	return false
}

func ValidateFirmwareBytes(data []byte) error {
	if len(data) == 0 {
		return ErrEmptyFirmware
	}
	if len(data) > protocol.MaxFirmwareSize {
		return fmt.Errorf("%w: got %.2f MB (max 12 MB)", protocol.ErrFileTooLarge, float64(len(data))/(1024*1024))
	}
	return nil
}

type Settings struct {
	PortOverride string `json:"portOverride"`
	BaudRate     int    `json:"baudRate"`
}

type Status struct {
	State        State   `json:"state"`
	PortName     string  `json:"portName"`
	BaudRate     int     `json:"baudRate"`
	Progress     float64 `json:"progress"`
	BytesSent    int     `json:"bytesSent"`
	TotalBytes   int     `json:"totalBytes"`
	SpeedKBps    float64 `json:"speedKBps"`
	FileName     string  `json:"fileName"`
	Message      string  `json:"message"`
	RecoveryHint string  `json:"recoveryHint"`
}

type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
}

type Hooks struct {
	OnStatus func(Status)
	OnLog    func(LogEntry)
}
