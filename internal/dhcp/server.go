package dhcp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// Lease describes the active DHCPv4 lease granted to the USB-connected iPhone.
type Lease struct {
	MAC       string    `json:"mac"`
	IP        string    `json:"ip"`
	Hostname  string    `json:"hostname,omitempty"`
	GrantedAt time.Time `json:"granted_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Options configures the embedded DHCPv4 server.
type Options struct {
	Interface     string
	ListenAddr    string // Defaults to "0.0.0.0:67"
	ServerIP      netip.Addr
	ClientIP      netip.Addr
	SubnetMask    netip.Addr
	LeaseDuration time.Duration
	WPADURL       string // Optional Option 252 PAC URL
	OnLease       func(Lease)
}

// Server is a lightweight single-client DHCPv4 server bound to the iPhone USB Ethernet interface.
type Server struct {
	opts  Options
	mu    sync.RWMutex
	lease *Lease
	conn  net.PacketConn
}

// NewServer constructs a DHCPv4 server.
func NewServer(opts Options) *Server {
	if opts.ListenAddr == "" {
		opts.ListenAddr = "0.0.0.0:67"
	}
	if opts.LeaseDuration <= 0 {
		opts.LeaseDuration = time.Hour
	}
	return &Server{opts: opts}
}

// Start binds the UDP socket and serves DHCP requests until ctx is canceled or Stop is called.
func (s *Server) Start(ctx context.Context) error {
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var sockErr error
			if err := c.Control(func(fd uintptr) {
				sockErr = bindSocketToInterface(fd, s.opts.Interface)
			}); err != nil {
				return err
			}
			return sockErr
		},
	}

	pc, err := lc.ListenPacket(ctx, "udp4", s.opts.ListenAddr)
	if err != nil {
		return fmt.Errorf("dhcp listen %s: %w", s.opts.ListenAddr, err)
	}

	s.mu.Lock()
	s.conn = pc
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()

	buf := make([]byte, 1500)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}

		reply, dst, ok := s.HandleBytes(buf[:n], addr)
		if !ok {
			continue
		}
		_, _ = pc.WriteTo(reply, dst)
	}
}

// Stop closes the underlying socket.
func (s *Server) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		err := s.conn.Close()
		s.conn = nil
		return err
	}
	return nil
}

// Lease returns a copy of the active lease, if one has been granted.
func (s *Server) Lease() (Lease, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lease == nil {
		return Lease{}, false
	}
	return *s.lease, true
}

// SetWPADURL updates the Option 252 PAC URL served in future DHCP replies.
func (s *Server) SetWPADURL(url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.WPADURL = url
}

// HandleBytes processes a single raw DHCPv4 message and returns the encoded reply and destination address.
func (s *Server) HandleBytes(raw []byte, src net.Addr) ([]byte, net.Addr, bool) {
	req, err := ParsePacket(raw)
	if err != nil || req.Op != BootRequest {
		return nil, nil, false
	}

	msgType := req.MessageType()
	switch msgType {
	case MsgDiscover:
		return s.buildReply(req, MsgOffer, src), replyDestination(req, src), true
	case MsgRequest:
		if reqIP, ok := req.RequestedIP(); ok && reqIP != s.opts.ClientIP {
			return s.buildNak(req), replyDestination(req, src), true
		}
		lease := Lease{
			MAC:       req.ClientMAC().String(),
			IP:        s.opts.ClientIP.String(),
			Hostname:  req.Hostname(),
			GrantedAt: time.Now(),
			ExpiresAt: time.Now().Add(s.opts.LeaseDuration),
		}
		s.mu.Lock()
		s.lease = &lease
		cb := s.opts.OnLease
		s.mu.Unlock()
		if cb != nil {
			cb(lease)
		}
		return s.buildReply(req, MsgAck, src), replyDestination(req, src), true
	case MsgInform:
		return s.buildReply(req, MsgAck, src), replyDestination(req, src), true
	case MsgRelease:
		s.mu.Lock()
		s.lease = nil
		s.mu.Unlock()
		return nil, nil, false
	default:
		return nil, nil, false
	}
}

func (s *Server) buildReply(req *Packet, replyType byte, _ net.Addr) []byte {
	s.mu.RLock()
	wpad := s.opts.WPADURL
	s.mu.RUnlock()

	srv4 := s.opts.ServerIP.As4()
	cli4 := s.opts.ClientIP.As4()
	mask4 := s.opts.SubnetMask.As4()

	resp := &Packet{
		Op:     BootReply,
		HType:  req.HType,
		HLen:   req.HLen,
		XID:    req.XID,
		Flags:  req.Flags,
		CIAddr: req.CIAddr,
		YIAddr: cli4,
		SIAddr: srv4,
		GIAddr: req.GIAddr,
		CHAddr: req.CHAddr,
	}
	if replyType == MsgAck && req.MessageType() == MsgInform {
		resp.YIAddr = [4]byte{}
	}

	leaseSecs := uint32(s.opts.LeaseDuration.Seconds())
	leaseBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(leaseBytes, leaseSecs)

	t1Bytes := make([]byte, 4)
	binary.BigEndian.PutUint32(t1Bytes, leaseSecs/2)

	t2Bytes := make([]byte, 4)
	binary.BigEndian.PutUint32(t2Bytes, (leaseSecs*7)/8)

	opts := []Option{
		{Code: OptMsgType, Value: []byte{replyType}},
		{Code: OptServerID, Value: srv4[:]},
		{Code: OptSubnetMask, Value: mask4[:]},
		{Code: OptRouter, Value: srv4[:]},
		{Code: OptDNS, Value: srv4[:]},
	}
	if req.MessageType() != MsgInform {
		opts = append(opts,
			Option{Code: OptLeaseTime, Value: leaseBytes},
			Option{Code: OptRenewalTime, Value: t1Bytes},
			Option{Code: OptRebindTime, Value: t2Bytes},
		)
	}
	if wpad != "" {
		opts = append(opts, Option{Code: OptWPAD, Value: []byte(wpad)})
	}
	return resp.Marshal(opts)
}

func (s *Server) buildNak(req *Packet) []byte {
	srv4 := s.opts.ServerIP.As4()
	resp := &Packet{
		Op:     BootReply,
		HType:  req.HType,
		HLen:   req.HLen,
		XID:    req.XID,
		Flags:  req.Flags,
		SIAddr: srv4,
		GIAddr: req.GIAddr,
		CHAddr: req.CHAddr,
	}
	return resp.Marshal([]Option{
		{Code: OptMsgType, Value: []byte{MsgNak}},
		{Code: OptServerID, Value: srv4[:]},
	})
}

func replyDestination(req *Packet, src net.Addr) net.Addr {
	// If the caller is a real UDP unicast address on a non-zero IP (renewal or test), reply directly.
	if udp, ok := src.(*net.UDPAddr); ok && udp.IP != nil && !udp.IP.IsUnspecified() && req.Flags&0x8000 == 0 {
		return udp
	}
	return &net.UDPAddr{IP: net.IPv4bcast, Port: 68}
}
