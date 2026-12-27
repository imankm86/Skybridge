package ui

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"time"

	"skybridge/internal/config"
	"skybridge/internal/control"
	"skybridge/internal/netif"
	"skybridge/internal/usb"
)

//go:embed index.html
var indexHTML []byte

// DaemonClient is the subset of control.Client used by the embedded Web UI.
type DaemonClient interface {
	Status(ctx context.Context) (control.StatusSnapshot, error)
	Start(ctx context.Context) (control.StatusSnapshot, error)
	Stop(ctx context.Context) (control.StatusSnapshot, error)
	SetMode(ctx context.Context, mode config.Mode) (control.StatusSnapshot, error)
	SetDirection(ctx context.Context, dir config.Direction, phoneProxyPort int) (control.StatusSnapshot, error)
	SetAutoStart(ctx context.Context, enabled bool) (control.StatusSnapshot, error)
	CheckUSB(ctx context.Context) (control.StatusSnapshot, error)
	Doctor(ctx context.Context) (control.DoctorReport, error)
}

type uiStatus struct {
	control.StatusSnapshot
	DaemonOffline bool `json:"daemon_offline,omitempty"`
}

// Handler returns an http.Handler serving the compact SkyBridge Web Control Panel.
func Handler(client DaemonClient) http.Handler {
	usbDetector := usb.NewDetector("")
	netMgr := netif.NewManager()

	fallbackStatus := func(ctx context.Context) uiStatus {
		usbSt, _ := usbDetector.Detect(ctx)
		upSt, _ := netMgr.DetectUpstream(ctx, "", usbSt.InterfaceName)
		if upSt.Interface != "" {
			online, captive, msg := netMgr.ProbeInternet(ctx, config.Default().CaptiveProbeURL)
			upSt.Online = online
			upSt.CaptivePortal = captive
			upSt.ProbeMessage = msg
		}
		return uiStatus{
			StatusSnapshot: control.StatusSnapshot{
				State:     "offline",
				Mode:      config.ModeNAT,
				USB:       usbSt,
				Upstream:  upSt,
				UpdatedAt: time.Now(),
			},
			DaemonOffline: true,
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		st, err := client.Status(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/check-usb", func(w http.ResponseWriter, r *http.Request) {
		st, err := client.CheckUSB(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/start", func(w http.ResponseWriter, r *http.Request) {
		st, err := client.Start(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/stop", func(w http.ResponseWriter, r *http.Request) {
		st, err := client.Stop(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/mode", func(w http.ResponseWriter, r *http.Request) {
		var req control.ModeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		st, err := client.SetMode(r.Context(), req.Mode)
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/direction", func(w http.ResponseWriter, r *http.Request) {
		var req control.DirectionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		st, err := client.SetDirection(r.Context(), req.Direction, req.PhoneProxyPort)
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/auto", func(w http.ResponseWriter, r *http.Request) {
		var req control.AutoRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		st, err := client.SetAutoStart(r.Context(), req.Enabled)
		if err != nil {
			writeJSON(w, http.StatusOK, fallbackStatus(r.Context()))
			return
		}
		writeJSON(w, http.StatusOK, uiStatus{StatusSnapshot: st})
	})

	mux.HandleFunc("/api/doctor", func(w http.ResponseWriter, r *http.Request) {
		rep, err := client.Doctor(r.Context())
		if err != nil {
			fb := fallbackStatus(r.Context())
			checks := []control.DoctorCheck{
				{
					Name:   "Background Daemon",
					Status: "warn",
					Detail: "skybridged is not running",
					Hint:   "Run ./scripts/install.sh on your MacBook to install and start the LaunchDaemon.",
				},
			}
			if fb.USB.USBConnected {
				checks = append(checks, control.DoctorCheck{
					Name:   "iPhone USB Link",
					Status: "ok",
					Detail: fb.USB.InterfaceName,
				})
			} else {
				checks = append(checks, control.DoctorCheck{
					Name:   "iPhone USB Link",
					Status: "warn",
					Detail: "No iPhone detected over USB",
					Hint:   "Connect with a data cable and unlock your iPhone.",
				})
			}
			writeJSON(w, http.StatusOK, control.DoctorReport{CheckedAt: time.Now(), Checks: checks})
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})

	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
