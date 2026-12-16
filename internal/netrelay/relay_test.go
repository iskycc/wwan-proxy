package netrelay

import (
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestBidirectionalCopiesAndCountsBothDirections(t *testing.T) {
	client, relayClient := net.Pipe()
	relayUpstream, upstream := net.Pipe()
	defer client.Close()
	defer upstream.Close()
	var upload, download atomic.Uint64
	done := make(chan error, 1)
	go func() { done <- Bidirectional(relayClient, relayUpstream, time.Minute, &upload, &download, nil) }()

	go func() { _, _ = client.Write([]byte("upload")) }()
	got := make([]byte, len("upload"))
	if _, err := io.ReadFull(upstream, got); err != nil || string(got) != "upload" {
		t.Fatalf("upload=%q err=%v", got, err)
	}
	go func() { _, _ = upstream.Write([]byte("download")) }()
	got = make([]byte, len("download"))
	if _, err := io.ReadFull(client, got); err != nil || string(got) != "download" {
		t.Fatalf("download=%q err=%v", got, err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && (upload.Load() != uint64(len("upload")) || download.Load() != uint64(len("download"))) {
		time.Sleep(time.Millisecond)
	}
	if upload.Load() != uint64(len("upload")) || download.Load() != uint64(len("download")) {
		t.Fatalf("upload=%d download=%d", upload.Load(), download.Load())
	}
	_ = client.Close()
	_ = upstream.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not stop")
	}
}

func TestBidirectionalSharedIdleWatchdogClosesTunnel(t *testing.T) {
	client, relayClient := net.Pipe()
	relayUpstream, upstream := net.Pipe()
	defer client.Close()
	defer upstream.Close()
	var upload, download atomic.Uint64
	done := make(chan error, 1)
	go func() {
		done <- Bidirectional(relayClient, relayUpstream, 20*time.Millisecond, &upload, &download, nil)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("idle relay remained open")
	}
}

func TestTCPRelayHalfClose(t *testing.T) {
	ln := listenRelayTest(t)
	defer ln.Close()
	exchangeTCP(t, ln)
}

func BenchmarkTCPRelay(b *testing.B) {
	ln := listenRelayTest(b)
	defer ln.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		exchangeTCP(b, ln)
	}
}

func listenRelayTest(tb testing.TB) *net.TCPListener {
	tb.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		tb.Fatal(err)
	}
	return ln
}

func exchangeTCP(tb testing.TB, ln *net.TCPListener) {
	tb.Helper()
	pair := func() (*net.TCPConn, *net.TCPConn) {
		conn, err := net.DialTCP("tcp4", nil, ln.Addr().(*net.TCPAddr))
		if err != nil {
			tb.Fatal(err)
		}
		peer, err := ln.AcceptTCP()
		if err != nil {
			conn.Close()
			tb.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		return conn, peer
	}
	client, in := pair()
	defer client.Close()
	upstream, out := pair()
	defer upstream.Close()
	var upload, download atomic.Uint64
	done := make(chan error, 1)
	go func() { done <- Bidirectional(in, out, time.Second, &upload, &download, nil) }()
	send := func(from, to *net.TCPConn, body string) {
		tb.Helper()
		if _, err := io.WriteString(from, body); err != nil {
			tb.Fatal(err)
		}
		if err := from.CloseWrite(); err != nil {
			tb.Fatal(err)
		}
		got, err := io.ReadAll(to)
		if err != nil || string(got) != body {
			tb.Fatalf("read %q, err = %v", got, err)
		}
	}
	send(client, upstream, "hello")
	send(upstream, client, "response")
	if err := <-done; err != nil || upload.Load() != 5 || download.Load() != 8 {
		tb.Fatalf("relay counts = %d/%d, err = %v", upload.Load(), download.Load(), err)
	}
}
