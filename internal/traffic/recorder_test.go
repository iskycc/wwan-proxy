package traffic

import (
	"fmt"
	"net"
	"testing"
	"time"
)

func TestFlowCountsLiveTrafficAndDrainsOnce(t *testing.T) {
	now := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	recorder := NewRecorder(now)
	source := IP(&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.15"), Port: 54321})
	target := Host("WWW.Example.Test.")
	if source.String() != "192.0.2.15" || target.String() != "www.example.test" {
		t.Fatalf("invalid labels: %q, %q", source.String(), target.String())
	}
	stream := recorder.Open(7, source, target)
	upload, download := stream.Counters()
	upload.Add(36)
	download.Add(300)

	check := func(got map[Key]Bytes, want Bytes) {
		t.Helper()
		if len(got) != 2 || got[Key{Hour(now), 7, Source, source}] != want ||
			got[Key{Hour(now), 7, Destination, target}] != want {
			t.Fatalf("usage = %+v, want %+v per label", got, want)
		}
	}
	check(recorder.Drain(now), Bytes{36, 300})
	upload.Add(4)
	download.Add(29)
	stream.Close()
	check(recorder.Drain(now), Bytes{4, 29})
	if data := recorder.Drain(now); len(data) != 0 {
		t.Fatalf("old traffic was counted twice: %+v", data)
	}
}

func TestTrafficDetailLimitPreservesTotals(t *testing.T) {
	now := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	recorder := NewRecorder(now)
	source := Host("2001:db8::1")
	for i := 0; i < maxLabels; i++ {
		host := Host(fmt.Sprintf("node-%d.example.test", i))
		recorder.Add(1, source, host, Bytes{Upload: 1})
	}
	recorder.Drain(now)

	more := Host("another.example.test")
	recorder.Add(1, source, more, Bytes{Upload: 4, Download: 5})
	usage := recorder.Drain(now.Add(time.Hour))
	if usage[Key{Hour(now), 1, Destination, Label{}}] != (Bytes{4, 5}) ||
		usage[Key{Hour(now), 1, Source, source}] != (Bytes{4, 5}) {
		t.Fatalf("overflow usage = %+v", usage)
	}
	recorder.Add(1, source, more, Bytes{Download: 7})
	usage = recorder.Drain(now.Add(time.Hour))
	if usage[Key{Hour(now.Add(time.Hour)), 1, Destination, more}].Download != 7 {
		t.Fatalf("new hour usage = %+v", usage)
	}
}
