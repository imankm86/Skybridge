package proxy

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Stats holds live proxy traffic metrics.
type Stats struct {
	ActiveConns int64  `json:"active_conns"`
	TotalConns  uint64 `json:"total_conns"`
	BytesTX     uint64 `json:"bytes_tx"` // Client -> Internet
	BytesRX     uint64 `json:"bytes_rx"` // Internet -> Client
}

// Options configures the dual HTTP/HTTPS CONNECT + SOCKS5 proxy and WPAD PAC server.
type Options struct {
	ProxyListenAddr string
	WPADListenAddr  string
	ProxyHost       string
	ProxyPort       int
	DialTimeout     time.Duration
}

// Server serves HTTP/HTTPS CONNECT and SOCKS5 on one port, plus a WPAD PAC file on HTTP.
type Server struct {
	opts Options

	mu       sync.Mutex
	proxyLn  net.Listener
	wpadSrv  *http.Server
	dialer   net.Dialer
	active   atomic.Int64
	total    atomic.Uint64
	bytesTX  atomic.Uint64
	bytesRX  atomic.Uint64
}

// NewServer creates a new proxy Server.
func NewServer(opts Options) *Server {
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = 10 * time.Second
	}
	return &Server{
		opts:   opts,
		dialer: net.Dialer{Timeout: opts.DialTimeout, KeepAlive: 30 * time.Second},
	}
}

// Start runs both the proxy listener and the WPAD PAC HTTP server until ctx is canceled.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp4", s.opts.ProxyListenAddr)
	if err != nil {
		return fmt.Errorf("proxy listen %s: %w", s.opts.ProxyListenAddr, err)
	}

	mux := http.NewServeMux()
	pacBody := fmt.Sprintf(
		"function FindProxyForURL(url, host) {\n  if (isPlainHostName(host) || shExpMatch(host, \"*.local\") || isInNet(host, \"10.188.0.0\", \"255.255.255.0\")) {\n    return \"DIRECT\";\n  }\n  return \"PROXY %s:%d; SOCKS5 %s:%d; DIRECT\";\n}\n",
		s.opts.ProxyHost, s.opts.ProxyPort, s.opts.ProxyHost, s.opts.ProxyPort,
	)
	mux.HandleFunc("/wpad.dat", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, pacBody)
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})

	var wpadLn net.Listener
	var wpadSrv *http.Server
	if s.opts.WPADListenAddr != "" {
		wpadLn, err = net.Listen("tcp4", s.opts.WPADListenAddr)
		if err != nil {
			_ = ln.Close()
			return fmt.Errorf("wpad listen %s: %w", s.opts.WPADListenAddr, err)
		}
		wpadSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	}

	s.mu.Lock()
	s.proxyLn = ln
	s.wpadSrv = wpadSrv
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
		if wpadSrv != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = wpadSrv.Shutdown(shutdownCtx)
		}
	}()

	var wg sync.WaitGroup
	if wpadSrv != nil && wpadLn != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = wpadSrv.Serve(wpadLn)
		}()
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			continue
		}
		s.total.Add(1)
		go s.handleConn(ctx, conn)
	}

	wg.Wait()
	return nil
}

// Stop shuts down the proxy and WPAD listeners.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proxyLn != nil {
		_ = s.proxyLn.Close()
		s.proxyLn = nil
	}
	if s.wpadSrv != nil {
		_ = s.wpadSrv.Close()
		s.wpadSrv = nil
	}
}

// Stats returns a snapshot of current proxy counters.
func (s *Server) Stats() Stats {
	return Stats{
		ActiveConns: s.active.Load(),
		TotalConns:  s.total.Load(),
		BytesTX:     s.bytesTX.Load(),
		BytesRX:     s.bytesRX.Load(),
	}
}

func (s *Server) handleConn(ctx context.Context, client net.Conn) {
	s.active.Add(1)
	defer s.active.Add(-1)
	defer client.Close()

	br := bufio.NewReader(client)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 0x05 {
		s.handleSOCKS5(ctx, client, br)
		return
	}
	s.handleHTTP(ctx, client, br)
}

func (s *Server) handleHTTP(ctx context.Context, client net.Conn, br *bufio.Reader) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	defer req.Body.Close()

	if req.Method == http.MethodConnect {
		target := req.Host
		if !strings.Contains(target, ":") {
			target += ":443"
		}
		upstream, err := s.dialer.DialContext(ctx, "tcp", target)
		if err != nil {
			_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		defer upstream.Close()
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		s.pipe(client, br, upstream)
		return
	}

	// Plain HTTP proxy request: strip hop-by-hop headers and forward natively.
	req.RequestURI = ""
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authenticate")
	req.Header.Del("Proxy-Authorization")

	tr := &http.Transport{
		DialContext:           s.dialer.DialContext,
		ForceAttemptHTTP2:     false,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	defer tr.CloseIdleConnections()

	resp, err := tr.RoundTrip(req.WithContext(ctx))
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer resp.Body.Close()
	cw := &countingWriter{w: client, counter: &s.bytesRX}
	_ = resp.Write(cw)
}

func (s *Server) handleSOCKS5(ctx context.Context, client net.Conn, br *bufio.Reader) {
	// Greeting: VER(1) NMETHODS(1) METHODS(NMETHODS)
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	// Accept NO AUTH (0x00)
	if _, err := client.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	// Request: VER(1) CMD(1) RSV(1) ATYP(1)
	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(br, reqHdr); err != nil || reqHdr[0] != 0x05 {
		return
	}
	if reqHdr[1] != 0x01 { // Only CONNECT supported
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	var host string
	switch reqHdr[3] {
	case 0x01: // IPv4
		ip := make([]byte, 4)
		if _, err := io.ReadFull(br, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	case 0x03: // Domain
		lb, err := br.ReadByte()
		if err != nil {
			return
		}
		dom := make([]byte, lb)
		if _, err := io.ReadFull(br, dom); err != nil {
			return
		}
		host = string(dom)
	case 0x04: // IPv6
		ip := make([]byte, 16)
		if _, err := io.ReadFull(br, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	default:
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(br, portBuf[:]); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf[:])
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))

	upstream, err := s.dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()

	// Reply success
	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	s.pipe(client, br, upstream)
}

func (s *Server) pipe(client net.Conn, clientReader io.Reader, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n, _ := io.Copy(upstream, clientReader)
		s.bytesTX.Add(uint64(n))
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		n, _ := io.Copy(client, upstream)
		s.bytesRX.Add(uint64(n))
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

type countingWriter struct {
	w       io.Writer
	counter *atomic.Uint64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		c.counter.Add(uint64(n))
	}
	return n, err
}
