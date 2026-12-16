// Package traffic accounts for client and destination usage at the proxy.
package traffic

import (
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const Retention = 7 * 24 * time.Hour

// Limit the detailed labels retained per outlet, group, and recording hour.
// Additional labels still contribute to the totals through the empty label.
const maxLabels = 512

type Group uint8

const (
	Source Group = iota + 1
	Destination
)

type Bytes struct {
	Upload   uint64 `json:"upload_bytes"`
	Download uint64 `json:"download_bytes"`
}

func (b Bytes) Add(delta Bytes) Bytes {
	return Bytes{Upload: b.Upload + delta.Upload, Download: b.Download + delta.Download}
}

type Label struct {
	ip   netip.Addr
	host string
}

func (l Label) String() string {
	if l.ip.IsValid() {
		return l.ip.String()
	}
	return l.host
}

func IP(addr net.Addr) Label {
	var ip netip.Addr
	switch value := addr.(type) {
	case *net.TCPAddr:
		if value != nil {
			ip = value.AddrPort().Addr()
		}
	case *net.UDPAddr:
		if value != nil {
			ip = value.AddrPort().Addr()
		}
	default:
		if addr != nil {
			host, _, err := net.SplitHostPort(addr.String())
			if err == nil {
				ip, _ = netip.ParseAddr(host)
			}
		}
	}
	return Label{ip: ip.Unmap().WithZone("")}
}

// Host accepts the host from the proxy's target address. Only a bounded DNS
// name or an IP can become a label.
func Host(host string) Label {
	if ip, err := netip.ParseAddr(host); err == nil {
		return Label{ip: ip.Unmap().WithZone("")}
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) == 0 || len(host) > 253 {
		return Label{}
	}
	for _, c := range host {
		if c != '.' && c != '-' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			return Label{}
		}
	}
	return Label{host: strings.Clone(strings.ToLower(host))}
}

func Hour(at time.Time) int64 {
	return at.Truncate(time.Hour).Unix()
}

func EarliestHour(at time.Time) int64 {
	return Hour(at.Add(time.Hour - Retention))
}

type Key struct {
	Hour     int64
	ServerID int64
	Group    Group
	Label    Label
}

type series struct {
	serverID int64
	group    Group
}

// Recorder accumulates deltas in memory. Long streams use private counters
// that the collector can drain while both directions are still forwarding.
type Recorder struct {
	mu      sync.Mutex
	hour    int64
	buckets map[series]map[Label]Bytes
	flows   map[*Flow]struct{}
}

func NewRecorder(now time.Time) *Recorder {
	return &Recorder{
		hour: Hour(now), buckets: make(map[series]map[Label]Bytes), flows: make(map[*Flow]struct{}),
	}
}

type Flow struct {
	recorder         *Recorder
	serverID         int64
	source, target   Label
	upload, download atomic.Uint64
}

// Open registers a stream. Close it after both directions finish updating it.
func (r *Recorder) Open(serverID int64, source, target Label) *Flow {
	if r == nil || serverID <= 0 {
		return nil
	}
	f := &Flow{recorder: r, serverID: serverID, source: source, target: target}
	r.mu.Lock()
	r.flows[f] = struct{}{}
	r.mu.Unlock()
	return f
}

func (f *Flow) Counters() (upload, download *atomic.Uint64) {
	if f == nil {
		return nil, nil
	}
	return &f.upload, &f.download
}

func (f *Flow) Close() {
	if f == nil {
		return
	}
	r := f.recorder
	r.mu.Lock()
	r.drainFlow(f)
	delete(r.flows, f)
	r.mu.Unlock()
}

func (r *Recorder) Add(serverID int64, source, target Label, delta Bytes) {
	if r == nil || serverID <= 0 || delta == (Bytes{}) {
		return
	}
	r.mu.Lock()
	r.add(serverID, source, target, delta)
	r.mu.Unlock()
}

func (r *Recorder) add(serverID int64, source, target Label, delta Bytes) {
	r.addLabel(series{serverID, Source}, source, delta)
	r.addLabel(series{serverID, Destination}, target, delta)
}

func (r *Recorder) addLabel(key series, label Label, delta Bytes) {
	bucket := r.buckets[key]
	if bucket == nil {
		bucket = make(map[Label]Bytes)
		r.buckets[key] = bucket
	}
	previous, known := bucket[label]
	if !known && len(bucket) >= maxLabels {
		label = Label{}
		previous = bucket[label]
	}
	bucket[label] = previous.Add(delta)
}

func (r *Recorder) drainFlow(f *Flow) {
	delta := Bytes{Upload: f.upload.Swap(0), Download: f.download.Swap(0)}
	if delta != (Bytes{}) {
		r.add(f.serverID, f.source, f.target, delta)
	}
}

// Drain hands accumulated bytes to the persistence worker. Retain the labels
// for the hour so the detail limit applies across flushes.
func (r *Recorder) Drain(now time.Time) map[Key]Bytes {
	r.mu.Lock()
	defer r.mu.Unlock()
	for flow := range r.flows {
		r.drainFlow(flow)
	}
	usage := make(map[Key]Bytes)
	for s, bucket := range r.buckets {
		for label, delta := range bucket {
			if delta != (Bytes{}) {
				usage[Key{Hour: r.hour, ServerID: s.serverID, Group: s.group, Label: label}] = delta
				bucket[label] = Bytes{}
			}
		}
	}
	if hour := Hour(now); hour != r.hour {
		r.hour = hour
		clear(r.buckets)
	}
	return usage
}
