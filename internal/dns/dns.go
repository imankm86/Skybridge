package dns

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// UpstreamResolver fetches the active system DNS servers (e.g. via macOS `scutil --dns`).
type UpstreamResolver interface {
	Upstreams(ctx context.Context) ([]string, error)
}

// ScutilResolver reads active DNS nameservers from macOS `scutil --dns`.
type ScutilResolver struct {
	ExcludeIP string
}

func (r ScutilResolver) Upstreams(ctx context.Context) ([]string, error) {
	out, err := exec.CommandContext(ctx, "scutil", "--dns").CombinedOutput()
	if err != nil {
		return nil, err
	}
	return ParseScutilDNS(string(out), r.ExcludeIP), nil
}

// ParseScutilDNS extracts unique IPv4 upstream DNS servers (formatted as host:53) from `scutil --dns`.
func ParseScutilDNS(output, excludeIP string) []string {
	seen := make(map[string]struct{})
	var list []string
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "nameserver[") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		ipStr := strings.TrimSpace(parts[1])
		addr, err := netip.ParseAddr(ipStr)
		if err != nil || !addr.Is4() || addr.IsLoopback() || ipStr == excludeIP {
			continue
		}
		endpoint := net.JoinHostPort(ipStr, "53")
		if _, ok := seen[endpoint]; !ok {
			seen[endpoint] = struct{}{}
			list = append(list, endpoint)
		}
	}
	return list
}

type cacheEntry struct {
	payload   []byte
	expiresAt time.Time
}

// Options configures the DNS forwarder.
type Options struct {
	ListenAddr      string
	Resolver        UpstreamResolver
	FallbackServers []string
	RefreshInterval time.Duration
	QueryTimeout    time.Duration
}

// Forwarder listens on UDP and TCP and forwards DNS queries to the MacBook's live upstream resolvers.
type Forwarder struct {
	opts Options

	mu        sync.RWMutex
	upstreams []string
	cache     map[string]cacheEntry
	udpConn   net.PacketConn
	tcpLn     net.Listener

	queries   atomic.Uint64
	cacheHits atomic.Uint64
}

// NewForwarder creates a DNS Forwarder.
func NewForwarder(opts Options) *Forwarder {
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = 15 * time.Second
	}
	if opts.QueryTimeout <= 0 {
		opts.QueryTimeout = 3 * time.Second
	}
	if len(opts.FallbackServers) == 0 {
		opts.FallbackServers = []string{"1.1.1.1:53", "8.8.8.8:53"}
	}
	return &Forwarder{
		opts:  opts,
		cache: make(map[string]cacheEntry),
	}
}

// Start runs the UDP and TCP listeners until ctx is canceled.
func (f *Forwarder) Start(ctx context.Context) error {
	f.refreshUpstreams(ctx)

	udpConn, err := net.ListenPacket("udp4", f.opts.ListenAddr)
	if err != nil {
		return fmt.Errorf("dns udp listen %s: %w", f.opts.ListenAddr, err)
	}
	tcpLn, err := net.Listen("tcp4", f.opts.ListenAddr)
	if err != nil {
		_ = udpConn.Close()
		return fmt.Errorf("dns tcp listen %s: %w", f.opts.ListenAddr, err)
	}

	f.mu.Lock()
	f.udpConn = udpConn
	f.tcpLn = tcpLn
	f.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		ticker := time.NewTicker(f.opts.RefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = udpConn.Close()
				_ = tcpLn.Close()
				return
			case <-ticker.C:
				f.refreshUpstreams(ctx)
			}
		}
	}()

	go func() {
		defer wg.Done()
		f.serveUDP(ctx, udpConn)
	}()

	go func() {
		defer wg.Done()
		f.serveTCP(ctx, tcpLn)
	}()

	wg.Wait()
	return nil
}

// Stop closes both UDP and TCP DNS listeners.
func (f *Forwarder) Stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.udpConn != nil {
		_ = f.udpConn.Close()
		f.udpConn = nil
	}
	if f.tcpLn != nil {
		_ = f.tcpLn.Close()
		f.tcpLn = nil
	}
}

// Stats returns total queries handled and cache hits.
func (f *Forwarder) Stats() (queries, cacheHits uint64) {
	return f.queries.Load(), f.cacheHits.Load()
}

// Upstreams returns a snapshot of the currently active upstream DNS servers.
func (f *Forwarder) Upstreams() []string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]string, len(f.upstreams))
	copy(out, f.upstreams)
	return out
}

func (f *Forwarder) refreshUpstreams(ctx context.Context) {
	var servers []string
	if f.opts.Resolver != nil {
		if found, err := f.opts.Resolver.Upstreams(ctx); err == nil && len(found) > 0 {
			servers = found
		}
	}
	if len(servers) == 0 {
		servers = append([]string(nil), f.opts.FallbackServers...)
	}
	f.mu.Lock()
	f.upstreams = servers
	f.mu.Unlock()
}

func (f *Forwarder) serveUDP(ctx context.Context, pc net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		go func(query []byte, client net.Addr) {
			resp, err := f.Exchange(ctx, query, false)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(resp, client)
		}(pkt, addr)
	}
}

func (f *Forwarder) serveTCP(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go func(c net.Conn) {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(f.opts.QueryTimeout * 2))
			var lenBuf [2]byte
			if _, err := io.ReadFull(c, lenBuf[:]); err != nil {
				return
			}
			msgLen := binary.BigEndian.Uint16(lenBuf[:])
			if msgLen < 12 {
				return
			}
			query := make([]byte, msgLen)
			if _, err := io.ReadFull(c, query); err != nil {
				return
			}
			resp, err := f.Exchange(ctx, query, true)
			if err != nil {
				return
			}
			binary.BigEndian.PutUint16(lenBuf[:], uint16(len(resp)))
			_, _ = c.Write(lenBuf[:])
			_, _ = c.Write(resp)
		}(conn)
	}
}

// Exchange resolves a single DNS wire-format query using the cache or active upstreams.
func (f *Forwarder) Exchange(ctx context.Context, query []byte, useTCP bool) ([]byte, error) {
	if len(query) < 12 {
		return nil, errors.New("dns query too short")
	}
	f.queries.Add(1)

	key, cacheable := extractQuestionKey(query)
	if cacheable {
		if cached, ok := f.getCached(key); ok {
			f.cacheHits.Add(1)
			resp := make([]byte, len(cached))
			copy(resp, cached)
			resp[0], resp[1] = query[0], query[1] // Rewrite transaction ID
			return resp, nil
		}
	}

	upstreams := f.Upstreams()
	if len(upstreams) == 0 {
		upstreams = f.opts.FallbackServers
	}

	var lastErr error
	for _, srv := range upstreams {
		resp, err := f.forwardTo(ctx, srv, query, useTCP)
		if err == nil && len(resp) >= 12 {
			if cacheable && (resp[3]&0x0f) == 0 { // NOERROR
				f.putCached(key, resp, 30*time.Second)
			}
			return resp, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no upstream DNS servers available")
	}
	return nil, lastErr
}

func (f *Forwarder) forwardTo(ctx context.Context, upstream string, query []byte, useTCP bool) ([]byte, error) {
	d := net.Dialer{Timeout: f.opts.QueryTimeout}
	network := "udp4"
	if useTCP {
		network = "tcp4"
	}
	conn, err := d.DialContext(ctx, network, upstream)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(f.opts.QueryTimeout))

	if useTCP {
		var lenBuf [2]byte
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(query)))
		if _, err := conn.Write(lenBuf[:]); err != nil {
			return nil, err
		}
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}
		if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
			return nil, err
		}
		resp := make([]byte, binary.BigEndian.Uint16(lenBuf[:]))
		if _, err := io.ReadFull(conn, resp); err != nil {
			return nil, err
		}
		return resp, nil
	}

	if _, err := conn.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func (f *Forwarder) getCached(key string) ([]byte, bool) {
	f.mu.RLock()
	entry, ok := f.cache[key]
	f.mu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	return entry.payload, true
}

func (f *Forwarder) putCached(key string, payload []byte, ttl time.Duration) {
	cp := make([]byte, len(payload))
	copy(cp, payload)
	f.mu.Lock()
	if len(f.cache) > 512 {
		now := time.Now()
		for k, v := range f.cache {
			if now.After(v.expiresAt) {
				delete(f.cache, k)
			}
		}
	}
	f.cache[key] = cacheEntry{payload: cp, expiresAt: time.Now().Add(ttl)}
	f.mu.Unlock()
}

// extractQuestionKey builds a cache key from the first DNS question (qname + qtype + qclass).
func extractQuestionKey(msg []byte) (string, bool) {
	if len(msg) < 12 || binary.BigEndian.Uint16(msg[4:6]) != 1 {
		return "", false
	}
	idx := 12
	var labels []string
	for idx < len(msg) {
		l := int(msg[idx])
		idx++
		if l == 0 {
			break
		}
		if l&0xc0 != 0 || idx+l > len(msg) {
			return "", false
		}
		labels = append(labels, strings.ToLower(string(msg[idx:idx+l])))
		idx += l
	}
	if idx+4 > len(msg) {
		return "", false
	}
	qtype := binary.BigEndian.Uint16(msg[idx : idx+2])
	qclass := binary.BigEndian.Uint16(msg[idx+2 : idx+4])
	return fmt.Sprintf("%s|%d|%d", strings.Join(labels, "."), qtype, qclass), true
}
