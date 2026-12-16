package manager

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"wwan-proxy/internal/config"
	"wwan-proxy/internal/store"
	"wwan-proxy/internal/traffic"
)

func TestTrafficFlushRetriesUncommittedDeltas(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Server{Name: "traffic-test", Interface: "lo", Listen: "127.0.0.1:11367", Auth: config.Auth{Method: "none"}}
	if err := st.SaveServer(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	m := &Manager{
		store: st, log: slog.New(slog.NewTextHandler(io.Discard, nil)), traffic: traffic.NewRecorder(now),
		pendingTraffic: make(map[traffic.Key]traffic.Bytes),
	}
	client, site := traffic.Host("192.0.2.1"), traffic.Host("example.test")
	m.traffic.Add(cfg.ID, client, site, traffic.Bytes{Upload: 100})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	m.flushTraffic(canceled, now)

	m.traffic.Add(cfg.ID, client, site, traffic.Bytes{Upload: 25, Download: 50})
	m.flushTraffic(ctx, now)
	m.flushTraffic(ctx, now)

	hour := traffic.Hour(now)
	for _, group := range []traffic.Group{traffic.Source, traffic.Destination} {
		rank, err := st.RankTraffic(ctx, group, cfg.ID, hour, hour)
		if err != nil || rank.Total != (traffic.Bytes{Upload: 125, Download: 50}) || len(rank.Rows) != 1 {
			t.Fatalf("group %d recorded %+v, err = %v", group, rank, err)
		}
	}
}
