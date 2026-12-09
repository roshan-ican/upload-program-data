package serialport

import (
	"testing"
	"time"
)

type spyPort struct {
	closeCalls int
}

func (s *spyPort) Read(p []byte) (int, error)            { return 0, nil }
func (s *spyPort) Write(p []byte) (int, error)           { return len(p), nil }
func (s *spyPort) SetReadTimeout(t time.Duration) error  { return nil }
func (s *spyPort) ResetInputBuffer() error               { return nil }
func (s *spyPort) ResetOutputBuffer() error              { return nil }
func (s *spyPort) Close() error                          { s.closeCalls++; return nil }

func TestNormalizeDevicePath(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"COM3", `\\.\COM3`},
		{"com12", `\\.\COM12`},
		{`\\.\COM12`, `\\.\COM12`},
		{"  COM15  ", `\\.\COM15`},
	}
	for _, tc := range tests {
		if got := NormalizeDevicePath(tc.in); got != tc.want {
			t.Fatalf("NormalizeDevicePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDisplayName(t *testing.T) {
	if got := DisplayName(`\\.\COM12`); got != "COM12" {
		t.Fatalf("DisplayName = %q, want COM12", got)
	}
}

func TestSafePort_ClosesOnlyOnce(t *testing.T) {
	spy := &spyPort{}
	p := &safePort{inner: spy}

	_ = p.Close()
	_ = p.Close()
	_ = p.Close()

	if spy.closeCalls != 1 {
		t.Fatalf("inner Close called %d times, want 1", spy.closeCalls)
	}
}
