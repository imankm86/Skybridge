package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"skybridge/internal/config"
	"skybridge/internal/control"
	"skybridge/internal/usb"
)

type fakeDaemonClient struct {
	st control.StatusSnapshot
}

func (f *fakeDaemonClient) Status(context.Context) (control.StatusSnapshot, error) { return f.st, nil }
func (f *fakeDaemonClient) Start(context.Context) (control.StatusSnapshot, error) {
	f.st.Enabled = true
	f.st.State = "active"
	return f.st, nil
}
func (f *fakeDaemonClient) Stop(context.Context) (control.StatusSnapshot, error) {
	f.st.Enabled = false
	f.st.State = "idle"
	return f.st, nil
}
func (f *fakeDaemonClient) SetMode(_ context.Context, m config.Mode) (control.StatusSnapshot, error) {
	f.st.Mode = m
	return f.st, nil
}
func (f *fakeDaemonClient) SetDirection(_ context.Context, d config.Direction, port int) (control.StatusSnapshot, error) {
	f.st.Direction = d
	if port > 0 {
		f.st.PhoneProxyPort = port
	}
	return f.st, nil
}
func (f *fakeDaemonClient) SetAutoStart(_ context.Context, v bool) (control.StatusSnapshot, error) {
	f.st.AutoStart = v
	return f.st, nil
}
func (f *fakeDaemonClient) CheckUSB(context.Context) (control.StatusSnapshot, error) {
	f.st.USB = usb.DeviceStatus{USBConnected: true, InterfaceName: "en7", HardwarePort: "iPhone USB"}
	return f.st, nil
}
func (f *fakeDaemonClient) Doctor(context.Context) (control.DoctorReport, error) {
	return control.DoctorReport{CheckedAt: time.Now(), Checks: []control.DoctorCheck{{Name: "iPhone USB Link", Status: "ok", Detail: "en7"}}}, nil
}

func TestUIHandlerRoutes(t *testing.T) {
	fc := &fakeDaemonClient{st: control.StatusSnapshot{State: "idle", Mode: config.ModeNAT}}
	h := Handler(fc)

	// Index HTML serves the control panel
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Share Flight Wi-Fi") {
		t.Fatalf("unexpected index response: code=%d", rec.Code)
	}

	// POST /api/check-usb returns live USB status
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/check-usb", nil))
	var got uiStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal check-usb: %v", err)
	}
	if !got.USB.USBConnected || got.USB.InterfaceName != "en7" {
		t.Fatalf("expected en7 connected, got %+v", got.USB)
	}

	// POST /api/start activates sharing
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/start", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	if !got.Enabled || got.State != "active" {
		t.Fatalf("expected enabled/active, got %+v", got)
	}
}
