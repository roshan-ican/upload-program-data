package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"smbd-uploader/internal/mockboot"
	"smbd-uploader/internal/protocol"
	"smbd-uploader/internal/serialport"
	"smbd-uploader/internal/uploader"
)

// App exposes backend commands to the Wails frontend.
type App struct {
	ctx context.Context

	mu       sync.Mutex
	opener   serialport.Opener
	mgr      *uploader.Manager
	mockMode bool
	lastFile string
}

func NewApp() *App {
	return &App{
		opener: serialport.WindowsOpener{},
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.startManager(serialport.WindowsOpener{}, false)
}

func (a *App) shutdown(_ context.Context) {
	a.mu.Lock()
	mgr := a.mgr
	a.mu.Unlock()
	if mgr != nil {
		mgr.Stop()
	}
}

func (a *App) startManager(opener serialport.Opener, isMock bool) {
	a.mu.Lock()
	oldMgr := a.mgr
	a.opener = opener
	a.mockMode = isMock
	hooks := uploader.Hooks{
		OnStatus: func(st uploader.Status) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "uploader:status", st)
			}
		},
		OnLog: func(entry uploader.LogEntry) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "uploader:log", entry)
			}
		},
	}
	mgr := uploader.NewManager(opener, hooks)
	a.mgr = mgr
	a.mu.Unlock()

	if oldMgr != nil {
		oldMgr.Stop()
	}
	mgr.Start(a.ctx)
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "uploader:status", mgr.Status())
	}
}

// GetStatus returns the current board connection and flash progress snapshot.
func (a *App) GetStatus() uploader.Status {
	a.mu.Lock()
	mgr := a.mgr
	a.mu.Unlock()
	if mgr == nil {
		return uploader.Status{State: uploader.StateDisconnected}
	}
	return mgr.Status()
}

// GetSettings returns the current serial settings, limits, and mock-board mode flag.
func (a *App) GetSettings() map[string]any {
	a.mu.Lock()
	mgr := a.mgr
	mockMode := a.mockMode
	a.mu.Unlock()

	s := uploader.Settings{BaudRate: serialport.DefaultBaudRate}
	if mgr != nil {
		s = mgr.Settings()
	}
	return map[string]any{
		"portOverride":      s.PortOverride,
		"baudRate":          s.BaudRate,
		"mockMode":          mockMode,
		"maxFirmwareSizeMB": protocol.MaxFirmwareSize / (1024 * 1024),
		"allowedExtensions": uploader.AllowedExtensions,
	}
}

// ListUSBPorts enumerates currently attached USB serial ports for the Settings drawer.
func (a *App) ListUSBPorts() ([]serialport.PortInfo, error) {
	a.mu.Lock()
	opener := a.opener
	a.mu.Unlock()
	return opener.ListUSBPorts()
}

// UpdateSettings updates optional COM port / baud overrides and optionally toggles the mock board.
func (a *App) UpdateSettings(portOverride string, baudRate int, mockMode bool) error {
	a.mu.Lock()
	prevMock := a.mockMode
	a.mu.Unlock()

	if mockMode != prevMock {
		if mockMode {
			board := mockboot.NewBoard("MOCK-COM9", mockboot.Faults{
				EraseDelay: 350 * time.Millisecond,
			})
			a.startManager(board, true)
		} else {
			a.startManager(serialport.WindowsOpener{}, false)
		}
	}

	a.mu.Lock()
	mgr := a.mgr
	a.mu.Unlock()
	if mgr != nil {
		mgr.UpdateSettings(uploader.Settings{
			PortOverride: strings.TrimSpace(portOverride),
			BaudRate:     baudRate,
		})
	}
	return nil
}

// BrowseFirmware opens a native Windows firmware file picker and returns the selected path.
func (a *App) BrowseFirmware() (string, error) {
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select SMBD Firmware File (Max 12 MB)",
		Filters: []runtime.FileFilter{
			{DisplayName: "Firmware Files (*.bin, *.hex, *.elf, *.fw, *.dfu, *.uf2, *.img)", Pattern: "*.bin;*.hex;*.elf;*.fw;*.dfu;*.uf2;*.img"},
			{DisplayName: "Binary Firmware (*.bin)", Pattern: "*.bin"},
		},
	})
}

// FlashFile validates file extension and the 12 MB hard size cap before flashing via the state machine.
func (a *App) FlashFile(path string) error {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return fmt.Errorf("no firmware file selected")
	}
	if !uploader.IsAllowedFirmwareFile(cleanPath) {
		return fmt.Errorf("%w (%s): allowed types are %s",
			uploader.ErrUnsupported,
			filepath.Base(cleanPath),
			strings.Join(uploader.AllowedExtensions, ", "),
		)
	}

	info, err := os.Stat(cleanPath)
	if err != nil {
		return fmt.Errorf("stat firmware file: %w", err)
	}
	if info.Size() == 0 {
		return uploader.ErrEmptyFirmware
	}
	if info.Size() > protocol.MaxFirmwareSize {
		return fmt.Errorf("%w: %.2f MB exceeds 12 MB limit",
			protocol.ErrFileTooLarge,
			float64(info.Size())/(1024*1024),
		)
	}

	data, err := os.ReadFile(cleanPath)
	if err != nil {
		return fmt.Errorf("read firmware file: %w", err)
	}

	a.mu.Lock()
	a.lastFile = cleanPath
	mgr := a.mgr
	a.mu.Unlock()

	if mgr == nil {
		return uploader.ErrNotConnected
	}
	return mgr.Flash(a.ctx, filepath.Base(cleanPath), data)
}

// RetryLastFile flashes the most recently selected firmware file again (e.g. after pressing Reset).
func (a *App) RetryLastFile() error {
	a.mu.Lock()
	path := a.lastFile
	a.mu.Unlock()
	if path == "" {
		return fmt.Errorf("no previous firmware file to retry")
	}
	return a.FlashFile(path)
}
