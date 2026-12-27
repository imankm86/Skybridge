package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"skybridge/internal/config"
)

type stubHandler struct {
	st   StatusSnapshot
	logs []string
}

func (h *stubHandler) Status() StatusSnapshot { return h.st }
func (h *stubHandler) StartSharing(context.Context) error {
	h.st.Enabled = true
	h.st.State = "active"
	return nil
}
func (h *stubHandler) StopSharing(context.Context) error {
	h.st.Enabled = false
	h.st.State = "idle"
	return nil
}
func (h *stubHandler) SetMode(_ context.Context, m config.Mode) error {
	h.st.Mode = m
	return nil
}
func (h *stubHandler) SetDirection(_ context.Context, d config.Direction, port int) error {
	h.st.Direction = d
	if port > 0 {
		h.st.PhoneProxyPort = port
	}
	return nil
}
func (h *stubHandler) SetAutoStart(v bool) { h.st.AutoStart = v }
func (h *stubHandler) CheckUSB(context.Context) (StatusSnapshot, error) {
	h.st.USB.USBConnected = true
	h.st.USB.InterfaceName = "en7"
	return h.st, nil
}
func (h *stubHandler) Doctor(context.Context) DoctorReport {
	return DoctorReport{CheckedAt: time.Now(), Checks: []DoctorCheck{{Name: "usb", Status: "ok", Detail: "en7"}}}
}
func (h *stubHandler) Logs() []string { return h.logs }

func TestControlServerClientRoundTrip(t *testing.T) {
	// macOS sockaddr_un.sun_path is limited to 104 bytes, which t.TempDir() can exceed under /var/folders.
	dir, err := os.MkdirTemp("/tmp", "sb-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	stub := &stubHandler{
		st:   StatusSnapshot{State: "idle", Mode: config.ModeNAT, HostIP: "10.188.0.1", ClientIP: "10.188.0.2"},
		logs: []string{"booted"},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewServer(sock, stub)
	go func() { _ = srv.Start(ctx) }()
	time.Sleep(50 * time.Millisecond)

	cli := NewClient(sock)
	st, err := cli.Start(ctx)
	if err != nil || !st.Enabled || st.State != "active" {
		t.Fatalf("Start failed: st=%+v err=%v", st, err)
	}

	st, err = cli.CheckUSB(ctx)
	if err != nil || !st.USB.USBConnected || st.USB.InterfaceName != "en7" {
		t.Fatalf("CheckUSB failed: st=%+v err=%v", st, err)
	}

	st, err = cli.SetMode(ctx, config.ModeBoth)
	if err != nil || st.Mode != config.ModeBoth {
		t.Fatalf("SetMode failed: st=%+v err=%v", st, err)
	}

	st, err = cli.SetDirection(ctx, config.DirectionPhoneToMac, 8888)
	if err != nil || st.Direction != config.DirectionPhoneToMac || st.PhoneProxyPort != 8888 {
		t.Fatalf("SetDirection failed: st=%+v err=%v", st, err)
	}

	st, err = cli.SetAutoStart(ctx, true)
	if err != nil || !st.AutoStart {
		t.Fatalf("SetAutoStart failed: st=%+v err=%v", st, err)
	}

	doc, err := cli.Doctor(ctx)
	if err != nil || len(doc.Checks) != 1 {
		t.Fatalf("Doctor failed: doc=%+v err=%v", doc, err)
	}

	logs, err := cli.Logs(ctx)
	if err != nil || len(logs) != 1 || logs[0] != "booted" {
		t.Fatalf("Logs failed: logs=%v err=%v", logs, err)
	}

	st, err = cli.Stop(ctx)
	if err != nil || st.Enabled || st.State != "idle" {
		t.Fatalf("Stop failed: st=%+v err=%v", st, err)
	}
}
