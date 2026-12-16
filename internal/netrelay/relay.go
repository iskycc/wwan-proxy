// Package netrelay implements the high-throughput bidirectional stream copy
// used by SOCKS5 and HTTP CONNECT tunnels.
package netrelay

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"wwan-proxy/internal/traffic"
)

// Two buffers are held for the lifetime of every full-duplex tunnel. Keeping
// them at io.Copy's conventional size avoids reserving 256 KiB per connection
// while still amortizing socket reads and writes effectively.
const bufferSize = 32 * 1024

var bufferPool = sync.Pool{New: func() any {
	buffer := make([]byte, bufferSize)
	return &buffer
}}

type activityWriter struct {
	io.Writer
	counter *atomic.Uint64
	usage   *atomic.Uint64
	last    *atomic.Int64
}

func (w *activityWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if n > 0 {
		w.counter.Add(uint64(n))
		if w.usage != nil {
			w.usage.Add(uint64(n))
		}
		w.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// Bidirectional copies client-to-upstream and upstream-to-client concurrently.
// It uses pooled 32 KiB buffers and one shared idle watchdog. This avoids a
// SetDeadline syscall on every Read and Write, which is especially expensive
// when a TCP stream is passing through another SOCKS5 hop.
func Bidirectional(client, upstream net.Conn, idle time.Duration, upload, download *atomic.Uint64, flow *traffic.Flow) error {
	if idle <= 0 {
		idle = 5 * time.Minute
	}
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	watchdog := time.NewTimer(idle)
	watchdogStop := make(chan struct{})
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		for {
			select {
			case <-watchdogStop:
				return
			case <-watchdog.C:
				remaining := idle - time.Since(time.Unix(0, lastActivity.Load()))
				if remaining <= 0 {
					_ = client.Close()
					_ = upstream.Close()
					return
				}
				watchdog.Reset(remaining)
			}
		}
	}()
	defer func() {
		watchdog.Stop()
		close(watchdogStop)
		<-watchdogDone
	}()

	errCh := make(chan error, 2)
	copyOne := func(dst, src net.Conn, counter, usage *atomic.Uint64) {
		buffer := bufferPool.Get().(*[]byte)
		// TCPConn.WriteTo would bypass the pool and allocate a second buffer
		// when copying to our counting writer. Expose only the socket reader.
		reader := struct{ io.Reader }{src}
		_, err := io.CopyBuffer(&activityWriter{Writer: dst, counter: counter, usage: usage, last: &lastActivity}, reader, *buffer)
		bufferPool.Put(buffer)
		if closer, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		}
		errCh <- err
	}
	uploadUsage, downloadUsage := flow.Counters()
	go copyOne(upstream, client, upload, uploadUsage)
	go copyOne(client, upstream, download, downloadUsage)
	first := <-errCh
	if first != nil {
		_ = client.Close()
		_ = upstream.Close()
	}
	second := <-errCh
	_ = client.Close()
	_ = upstream.Close()
	if first != nil {
		return first
	}
	return second
}
