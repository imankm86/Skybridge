package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"skybridge/internal/config"
	"skybridge/internal/dhcp"
	"skybridge/internal/netif"
	"skybridge/internal/proxy"
	"skybridge/internal/usb"
)

// StatusSnapshot is the full runtime view returned by `GET /status`.
type StatusSnapshot struct {
	State               string              `json:"state"`
	Enabled             bool                `json:"enabled"`
	AutoStart           bool                `json:"auto_start"`
	Direction           config.Direction    `json:"direction"`
	PhoneProxyPort      int                 `json:"phone_proxy_port,omitempty"`
	LocalRelayAddr      string              `json:"local_relay_addr,omitempty"`
	PhoneProxyReachable bool                `json:"phone_proxy_reachable"`
	SysProxyActive      bool                `json:"sys_proxy_active"`
	Mode                config.Mode         `json:"mode"`
	HostIP         string            `json:"host_ip"`
	ClientIP       string            `json:"client_ip"`
	ProxyAddr      string            `json:"proxy_addr,omitempty"`
	WPADURL        string            `json:"wpad_url,omitempty"`
	USB            usb.DeviceStatus  `json:"usb"`
	Upstream       netif.UpstreamState `json:"upstream"`
	Lease          *dhcp.Lease       `json:"lease,omitempty"`
	DNSUpstreams   []string          `json:"dns_upstreams,omitempty"`
	DNSQueries     uint64            `json:"dns_queries"`
	DNSCacheHits   uint64            `json:"dns_cache_hits"`
	PFActive       bool              `json:"pf_active"`
	ProxyStats     proxy.Stats       `json:"proxy_stats"`
	SessionBytesIn uint64            `json:"session_bytes_in"`
	SessionBytesOut uint64           `json:"session_bytes_out"`
	RateInBPS      float64           `json:"rate_in_bps"`
	RateOutBPS     float64           `json:"rate_out_bps"`
	LastError      string            `json:"last_error,omitempty"`
	StartedAt      *time.Time        `json:"started_at,omitempty"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

// DoctorCheck is a single diagnostic check reported by `skybridge doctor`.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "fail"
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// DoctorReport is returned by `GET /doctor`.
type DoctorReport struct {
	CheckedAt time.Time     `json:"checked_at"`
	Checks    []DoctorCheck `json:"checks"`
}

// LogsResponse is returned by `GET /logs`.
type LogsResponse struct {
	Lines []string `json:"lines"`
}

// ModeRequest sets the sharing mode via `POST /mode`.
type ModeRequest struct {
	Mode config.Mode `json:"mode"`
}

// DirectionRequest switches sharing direction and optional iPhone proxy port via `POST /direction`.
type DirectionRequest struct {
	Direction      config.Direction `json:"direction"`
	PhoneProxyPort int              `json:"phone_proxy_port,omitempty"`
}

// AutoRequest toggles auto-start on USB plug-in via `POST /auto`.
type AutoRequest struct {
	Enabled bool `json:"enabled"`
}

// Handler is implemented by the supervisor to serve control API requests.
type Handler interface {
	Status() StatusSnapshot
	StartSharing(ctx context.Context) error
	StopSharing(ctx context.Context) error
	SetMode(ctx context.Context, mode config.Mode) error
	SetDirection(ctx context.Context, dir config.Direction, phoneProxyPort int) error
	SetAutoStart(enabled bool)
	CheckUSB(ctx context.Context) (StatusSnapshot, error)
	Doctor(ctx context.Context) DoctorReport
	Logs() []string
}

// Server exposes the JSON HTTP control API over a Unix domain socket.
type Server struct {
	socketPath string
	handler    Handler
	srv        *http.Server
	ln         net.Listener
}

// NewServer builds a control Server bound to socketPath.
func NewServer(socketPath string, h Handler) *Server {
	s := &Server{socketPath: socketPath, handler: h}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", s.handleStatus)
	mux.HandleFunc("/start", s.handleStart)
	mux.HandleFunc("/stop", s.handleStop)
	mux.HandleFunc("/mode", s.handleMode)
	mux.HandleFunc("/direction", s.handleDirection)
	mux.HandleFunc("/auto", s.handleAuto)
	mux.HandleFunc("/check-usb", s.handleCheckUSB)
	mux.HandleFunc("/doctor", s.handleDoctor)
	mux.HandleFunc("/logs", s.handleLogs)
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return s
}

// Start creates the Unix socket and serves until ctx is canceled.
func (s *Server) Start(ctx context.Context) error {
	if dir := filepath.Dir(s.socketPath); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	_ = os.Remove(s.socketPath)

	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen control socket %s: %w", s.socketPath, err)
	}
	// Allow local non-root CLI and Menu Bar app to control the LaunchDaemon.
	_ = os.Chmod(s.socketPath, 0o666)
	s.ln = ln

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutdownCtx)
		_ = os.Remove(s.socketPath)
	}()

	err = s.srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.handler.Status())
}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.handler.StartSharing(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.handler.Status())
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.handler.StopSharing(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.handler.Status())
}

func (s *Server) handleMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ModeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !req.Mode.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid mode %q", req.Mode)})
		return
	}
	if err := s.handler.SetMode(r.Context(), req.Mode); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.handler.Status())
}

func (s *Server) handleDirection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req DirectionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !req.Direction.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid direction %q", req.Direction)})
		return
	}
	if err := s.handler.SetDirection(r.Context(), req.Direction, req.PhoneProxyPort); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.handler.Status())
}

func (s *Server) handleAuto(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req AutoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.handler.SetAutoStart(req.Enabled)
	writeJSON(w, http.StatusOK, s.handler.Status())
}

func (s *Server) handleCheckUSB(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st, err := s.handler.CheckUSB(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.handler.Doctor(r.Context()))
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, LogsResponse{Lines: s.handler.Logs()})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Client talks to skybridged over the Unix socket.
type Client struct {
	socketPath string
	httpClient *http.Client
}

// NewClient constructs a Unix-socket IPC client.
func NewClient(socketPath string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		socketPath: socketPath,
		httpClient: &http.Client{Transport: tr, Timeout: 10 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://skybridge"+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach skybridged at %s: %w", c.socketPath, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil && errBody.Error != "" {
			return errors.New(errBody.Error)
		}
		return fmt.Errorf("daemon error (%d): %s", resp.StatusCode, string(raw))
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodGet, "/status", nil, &st)
	return st, err
}

func (c *Client) Start(ctx context.Context) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodPost, "/start", nil, &st)
	return st, err
}

func (c *Client) Stop(ctx context.Context) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodPost, "/stop", nil, &st)
	return st, err
}

func (c *Client) SetMode(ctx context.Context, mode config.Mode) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodPost, "/mode", ModeRequest{Mode: mode}, &st)
	return st, err
}

func (c *Client) SetDirection(ctx context.Context, dir config.Direction, phoneProxyPort int) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodPost, "/direction", DirectionRequest{Direction: dir, PhoneProxyPort: phoneProxyPort}, &st)
	return st, err
}

func (c *Client) SetAutoStart(ctx context.Context, enabled bool) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodPost, "/auto", AutoRequest{Enabled: enabled}, &st)
	return st, err
}

func (c *Client) CheckUSB(ctx context.Context) (StatusSnapshot, error) {
	var st StatusSnapshot
	err := c.do(ctx, http.MethodPost, "/check-usb", nil, &st)
	return st, err
}

func (c *Client) Doctor(ctx context.Context) (DoctorReport, error) {
	var rep DoctorReport
	err := c.do(ctx, http.MethodGet, "/doctor", nil, &rep)
	return rep, err
}

func (c *Client) Logs(ctx context.Context) ([]string, error) {
	var resp LogsResponse
	err := c.do(ctx, http.MethodGet, "/logs", nil, &resp)
	return resp.Lines, err
}
