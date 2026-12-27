package proxy

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func findFreeAddr(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free addr: %v", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	return addr.String(), addr.Port
}

func TestProxyHTTPConnectSOCKS5AndWPAD(t *testing.T) {
	echoAddr, stopEcho := startEchoServer(t)
	defer stopEcho()

	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello-from-target")
	}))
	defer httpTarget.Close()

	proxyAddr, proxyPort := findFreeAddr(t)
	wpadAddr, _ := findFreeAddr(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewServer(Options{
		ProxyListenAddr: proxyAddr,
		WPADListenAddr:  wpadAddr,
		ProxyHost:       "127.0.0.1",
		ProxyPort:       proxyPort,
	})
	go func() { _ = srv.Start(ctx) }()
	time.Sleep(50 * time.Millisecond)

	// 1. Verify WPAD PAC endpoint
	resp, err := http.Get("http://" + wpadAddr + "/wpad.dat")
	if err != nil {
		t.Fatalf("GET wpad.dat: %v", err)
	}
	pac, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(pac), fmt.Sprintf("PROXY 127.0.0.1:%d", proxyPort)) {
		t.Fatalf("unexpected PAC body: %s", string(pac))
	}

	// 2. Verify HTTP CONNECT tunnel
	conn, err := net.Dial("tcp4", proxyAddr)
	if err != nil {
		t.Fatalf("dial proxy for CONNECT: %v", err)
	}
	_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", echoAddr, echoAddr)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("CONNECT failed: line=%q err=%v", statusLine, err)
	}
	_, _ = br.ReadString('\n') // blank line
	_, _ = io.WriteString(conn, "ping-connect")
	buf := make([]byte, len("ping-connect"))
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatalf("read CONNECT echo: %v", err)
	}
	if string(buf) != "ping-connect" {
		t.Fatalf("got %q want ping-connect", string(buf))
	}
	conn.Close()

	// 3. Verify SOCKS5 tunnel
	sconn, err := net.Dial("tcp4", proxyAddr)
	if err != nil {
		t.Fatalf("dial proxy for SOCKS5: %v", err)
	}
	_, _ = sconn.Write([]byte{0x05, 0x01, 0x00})
	greet := make([]byte, 2)
	if _, err := io.ReadFull(sconn, greet); err != nil || greet[0] != 0x05 || greet[1] != 0x00 {
		t.Fatalf("SOCKS5 greeting failed: %v %x", err, greet)
	}
	host, portStr, _ := net.SplitHostPort(echoAddr)
	portNum, _ := strconv.Atoi(portStr)
	req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}
	req = append(req, []byte(host)...)
	var pbuf [2]byte
	binary.BigEndian.PutUint16(pbuf[:], uint16(portNum))
	req = append(req, pbuf[:]...)
	_, _ = sconn.Write(req)

	reply := make([]byte, 10)
	if _, err := io.ReadFull(sconn, reply); err != nil || reply[1] != 0x00 {
		t.Fatalf("SOCKS5 CONNECT failed: %v %x", err, reply)
	}
	_, _ = io.WriteString(sconn, "ping-socks5")
	sbuf := make([]byte, len("ping-socks5"))
	if _, err := io.ReadFull(sconn, sbuf); err != nil {
		t.Fatalf("read SOCKS5 echo: %v", err)
	}
	if string(sbuf) != "ping-socks5" {
		t.Fatalf("got %q want ping-socks5", string(sbuf))
	}
	sconn.Close()

	// 4. Verify plain HTTP proxying
	httpConn, err := net.Dial("tcp4", proxyAddr)
	if err != nil {
		t.Fatalf("dial proxy for plain HTTP: %v", err)
	}
	_, _ = fmt.Fprintf(httpConn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", httpTarget.URL, strings.TrimPrefix(httpTarget.URL, "http://"))
	rawResp, _ := io.ReadAll(httpConn)
	httpConn.Close()
	if !strings.Contains(string(rawResp), "hello-from-target") {
		t.Fatalf("unexpected plain HTTP response: %s", string(rawResp))
	}

	st := srv.Stats()
	if st.TotalConns < 3 || st.BytesRX == 0 {
		t.Fatalf("expected stats to record traffic, got %+v", st)
	}
}
