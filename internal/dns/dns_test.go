package dns

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
)

type staticResolver struct {
	servers []string
}

func (s staticResolver) Upstreams(context.Context) ([]string, error) {
	return s.servers, nil
}

func buildTestQuery(txid uint16, domain string) []byte {
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[0:2], txid)
	binary.BigEndian.PutUint16(msg[2:4], 0x0100) // Standard query, RD=1
	binary.BigEndian.PutUint16(msg[4:6], 1)      // QDCOUNT=1
	for _, label := range splitDots(domain) {
		msg = append(msg, byte(len(label)))
		msg = append(msg, label...)
	}
	msg = append(msg, 0, 0, 1, 0, 1) // root, QTYPE=A, QCLASS=IN
	return msg
}

func splitDots(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '.' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func TestParseScutilDNS(t *testing.T) {
	sample := `DNS configuration
resolver #1
  nameserver[0] : 10.188.0.1
  nameserver[1] : 127.0.0.1
  nameserver[2] : 172.19.0.1
  nameserver[3] : 172.19.0.2
  nameserver[4] : fe80::1
resolver #2
  nameserver[0] : 172.19.0.1
`
	got := ParseScutilDNS(sample, "10.188.0.1")
	if len(got) != 2 || got[0] != "172.19.0.1:53" || got[1] != "172.19.0.2:53" {
		t.Fatalf("unexpected upstreams: %v", got)
	}
}

func TestForwarderUDPAndCache(t *testing.T) {
	// Spin up a local mock upstream DNS server on an ephemeral UDP port.
	mockUpstream, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("mock listen: %v", err)
	}
	defer mockUpstream.Close()

	var upstreamHits int
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := mockUpstream.ReadFrom(buf)
			if err != nil {
				return
			}
			upstreamHits++
			resp := make([]byte, n)
			copy(resp, buf[:n])
			resp[2] = 0x81 // QR=1, RD=1
			resp[3] = 0x80 // RA=1, RCODE=0 (NOERROR)
			_, _ = mockUpstream.WriteTo(resp, addr)
		}
	}()

	fwd := NewForwarder(Options{
		Resolver: staticResolver{servers: []string{mockUpstream.LocalAddr().String()}},
	})
	fwd.refreshUpstreams(context.Background())

	q1 := buildTestQuery(0x1111, "apple.com")
	r1, err := fwd.Exchange(context.Background(), q1, false)
	if err != nil {
		t.Fatalf("Exchange 1 failed: %v", err)
	}
	if binary.BigEndian.Uint16(r1[0:2]) != 0x1111 {
		t.Fatalf("unexpected txid in response 1: %x", r1[0:2])
	}

	// Second query for same domain with different TXID should hit cache and rewrite TXID.
	q2 := buildTestQuery(0x2222, "apple.com")
	r2, err := fwd.Exchange(context.Background(), q2, false)
	if err != nil {
		t.Fatalf("Exchange 2 failed: %v", err)
	}
	if binary.BigEndian.Uint16(r2[0:2]) != 0x2222 {
		t.Fatalf("expected rewritten txid 0x2222, got %x", r2[0:2])
	}
	queries, hits := fwd.Stats()
	if queries != 2 || hits != 1 {
		t.Fatalf("expected queries=2 hits=1, got queries=%d hits=%d", queries, hits)
	}
}
