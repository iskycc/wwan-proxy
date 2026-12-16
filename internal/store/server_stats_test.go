package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"wwan-proxy/internal/config"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return openTestStore(t)
}

func TestServerStatsSaveAndList(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	defer s.Close()

	cfg := testServer("stats", "127.0.0.1:11092")
	if err := s.SaveServer(ctx, &cfg); err != nil {
		t.Fatalf("save server: %v", err)
	}

	bucket := time.Date(2026, 8, 6, 8, 10, 0, 0, time.UTC)
	rows := []ServerStats{
		{
			ServerID:           cfg.ID,
			Bucket:             bucket,
			TCPUploadBytes:     100,
			TCPDownloadBytes:   200,
			ActiveConnections:  5,
			HeartbeatLatencyMs: 30,
			HeartbeatHealthy:   true,
			InstanceStartedAt:  bucket,
			CreatedAt:          bucket,
		},
		{
			ServerID:           cfg.ID,
			Bucket:             bucket.Add(time.Minute),
			TCPUploadBytes:     150,
			TCPDownloadBytes:   250,
			ActiveConnections:  6,
			HeartbeatLatencyMs: 40,
			HeartbeatHealthy:   true,
			InstanceStartedAt:  bucket,
			CreatedAt:          bucket.Add(time.Minute),
		},
	}
	if err := s.SaveServerStats(ctx, rows); err != nil {
		t.Fatalf("save: %v", err)
	}

	list, err := s.ListServerStats(ctx, ListServerStatsOptions{ServerID: cfg.ID, From: bucket, To: bucket.Add(time.Minute)})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(list))
	}
	if list[0].TCPUploadBytes != 100 {
		t.Fatalf("expected first row upload 100, got %d", list[0].TCPUploadBytes)
	}
	if list[1].TCPUploadBytes != 150 {
		t.Fatalf("expected second row upload 150, got %d", list[1].TCPUploadBytes)
	}

	hourList, err := s.ListServerStats(ctx, ListServerStatsOptions{
		ServerID: cfg.ID,
		From:     bucket.Add(-time.Minute),
		To:       bucket.Add(2 * time.Minute),
		Step:     "hour",
	})
	if err != nil {
		t.Fatalf("hour list: %v", err)
	}
	if len(hourList) != 1 {
		t.Fatalf("expected 1 hour row, got %d", len(hourList))
	}
	agg := hourList[0]
	if agg.TCPUploadBytes != 250 {
		t.Fatalf("expected hour upload 250, got %d", agg.TCPUploadBytes)
	}
	if agg.TCPDownloadBytes != 450 {
		t.Fatalf("expected hour download 450, got %d", agg.TCPDownloadBytes)
	}
	if agg.ActiveConnections != 6 {
		t.Fatalf("expected max active 6, got %d", agg.ActiveConnections)
	}
	if !agg.HeartbeatHealthy {
		t.Fatal("expected healthy OR true")
	}
	if agg.HeartbeatLatencyMs != 35 {
		t.Fatalf("expected avg latency 35, got %d", agg.HeartbeatLatencyMs)
	}
}

func TestServerStatsInvalidStep(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	defer s.Close()

	_, err := s.ListServerStats(ctx, ListServerStatsOptions{Step: "invalid"})
	if err == nil {
		t.Fatal("expected error for invalid step")
	}
}

func TestServerStatsSummaryAndPrune(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	defer s.Close()

	cfg := testServer("stats-summary", "127.0.0.1:11093")
	if err := s.SaveServer(ctx, &cfg); err != nil {
		t.Fatalf("save server: %v", err)
	}

	bucket := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Hour)
	rows := []ServerStats{
		{
			ServerID:           cfg.ID,
			Bucket:             bucket,
			TCPUploadBytes:     100,
			TCPDownloadBytes:   200,
			ActiveConnections:  5,
			HeartbeatLatencyMs: 30,
			HeartbeatHealthy:   true,
			InstanceStartedAt:  bucket,
			CreatedAt:          bucket,
		},
		{
			ServerID:           cfg.ID,
			Bucket:             bucket.Add(time.Minute),
			TCPUploadBytes:     150,
			TCPDownloadBytes:   250,
			ActiveConnections:  6,
			HeartbeatLatencyMs: 40,
			HeartbeatHealthy:   true,
			InstanceStartedAt:  bucket,
			CreatedAt:          bucket.Add(time.Minute),
		},
	}
	if err := s.SaveServerStats(ctx, rows); err != nil {
		t.Fatalf("save: %v", err)
	}

	sum, err := s.ServerStatsSummary(ctx, cfg.ID, bucket.Add(-time.Minute), bucket.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if sum.UploadBytes != 250 {
		t.Fatalf("expected upload 250, got %d", sum.UploadBytes)
	}
	if sum.DownloadBytes != 450 {
		t.Fatalf("expected download 450, got %d", sum.DownloadBytes)
	}
	if sum.AvgLatencyMs != 35 {
		t.Fatalf("expected avg latency 35, got %d", sum.AvgLatencyMs)
	}
	if sum.PeakActiveConnections != 6 {
		t.Fatalf("expected peak active 6, got %d", sum.PeakActiveConnections)
	}
	if sum.TotalBuckets != 2 {
		t.Fatalf("expected total buckets 2, got %d", sum.TotalBuckets)
	}
	if sum.HealthyBuckets != 2 {
		t.Fatalf("expected healthy buckets 2, got %d", sum.HealthyBuckets)
	}
	if sum.SuccessRate != 1 {
		t.Fatalf("expected success rate 1, got %f", sum.SuccessRate)
	}

	n, err := s.PruneServerStats(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 pruned rows, got %d", n)
	}

	list, err := s.ListServerStats(ctx, ListServerStatsOptions{ServerID: cfg.ID})
	if err != nil {
		t.Fatalf("list after prune: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 rows after prune, got %d", len(list))
	}
}

func TestServerStatsSimultaneousExits(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	defer s.Close()
	a, b := testServer("a", "127.0.0.1:11092"), testServer("b", "127.0.0.1:11093")
	for _, cfg := range []*config.Server{&a, &b} {
		if err := s.SaveServer(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, 8, 6, 23, 58, 0, 0, time.UTC)
	second, nextDay := start.Add(time.Minute), start.Add(2*time.Minute)
	if err := s.SaveServerStats(ctx, []ServerStats{
		{ServerID: a.ID, Bucket: start, TCPUploadBytes: 10, ActiveConnections: 7, HeartbeatLatencyMs: 10, TotalConnections: 5, ConnectionErrors: 1},
		{ServerID: b.ID, Bucket: start, HTTPUploadBytes: 20, ActiveConnections: 9, HeartbeatLatencyMs: 20, HeartbeatHealthy: true, TotalRequests: 3},
		{ServerID: b.ID, Bucket: start, HTTPUploadBytes: 1, ActiveConnections: 2, HeartbeatLatencyMs: 30},
		{ServerID: b.ID, Bucket: second, HTTPUploadBytes: 4, ActiveConnections: 13, HeartbeatLatencyMs: 60},
		{ServerID: a.ID, Bucket: nextDay, TCPUploadBytes: 5, ActiveConnections: 20, HeartbeatLatencyMs: 50},
		{ServerID: b.ID + 1, Bucket: start, HTTPUploadBytes: 100}, // deleted while queued
	}); err != nil {
		t.Fatal(err)
	}
	list := func(server int64, step string) []ServerStats {
		t.Helper()
		points, err := s.ListServerStats(ctx, ListServerStatsOptions{ServerID: server, From: start, To: nextDay, Step: step})
		if err != nil {
			t.Fatal(err)
		}
		return points
	}
	points := list(0, "minute")
	if len(points) != 3 || !points[0].Bucket.Equal(start) || points[0].TCPUploadBytes != 10 ||
		points[0].HTTPUploadBytes != 21 || points[0].ActiveConnections != 16 || points[0].HeartbeatLatencyMs != 20 {
		t.Fatalf("minute points = %+v", points)
	}
	for _, step := range []string{"hour", "day"} {
		points = list(0, step)
		if len(points) != 2 || !points[1].Bucket.Equal(nextDay) || points[0].ActiveConnections != 16 ||
			points[0].HeartbeatLatencyMs != 30 || !points[0].HeartbeatHealthy || points[0].HTTPUploadBytes != 25 ||
			points[1].ActiveConnections != 20 || points[1].HeartbeatHealthy {
			t.Fatalf("%s points = %+v", step, points)
		}
	}
	points = list(b.ID, "minute")
	if len(points) != 2 || points[0].ActiveConnections != 9 || points[0].HTTPUploadBytes != 21 {
		t.Fatalf("filtered points = %+v", points)
	}
	sum, err := s.ServerStatsSummary(ctx, 0, start, second)
	if err != nil || sum.PeakActiveConnections != 16 || sum.AvgLatencyMs != 30 || sum.TotalBuckets != 2 ||
		sum.HealthyBuckets != 1 || sum.UploadBytes != 35 || sum.SuccessRate != 0.875 {
		t.Fatalf("summary = %+v, err = %v", sum, err)
	}
	sum, err = s.ServerStatsSummary(ctx, a.ID, second, second)
	if err != nil || sum != (ServerStatsSummary{SuccessRate: 1}) {
		t.Fatalf("empty summary = %+v, err = %v", sum, err)
	}
}

func BenchmarkHourlyStatsWeek(b *testing.B) {
	ctx := context.Background()
	s, err := Open(filepath.Join(b.TempDir(), "stats.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for n := 0; n < 4; n++ {
		cfg := testServer(fmt.Sprintf("exit-%d", n), fmt.Sprintf("127.0.0.1:%d", 12000+n))
		if err := s.SaveServer(ctx, &cfg); err != nil {
			b.Fatal(err)
		}
		var rows [60]ServerStats
		for h := 0; h < 7*24; h++ {
			for m := range rows {
				rows[m] = ServerStats{ServerID: cfg.ID, Bucket: start.Add(time.Duration(h*60+m) * time.Minute),
					TCPUploadBytes: 1024, ActiveConnections: 10, HeartbeatLatencyMs: 20, InstanceStartedAt: start}
			}
			if err := s.SaveServerStats(ctx, rows[:]); err != nil {
				b.Fatal(err)
			}
		}
	}
	opts := ListServerStatsOptions{From: start, To: start.Add(7 * 24 * time.Hour), Step: "hour"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		points, err := s.ListServerStats(ctx, opts)
		if err != nil || len(points) != 168 {
			b.Fatalf("points = %d, err = %v", len(points), err)
		}
	}
}

func TestStatsIndexUpgradeKeepsHistory(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	defer s.Close()
	cfg := testServer("upgrade", "127.0.0.1:11095")
	if err := s.SaveServer(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE INDEX idx_server_stats_bucket ON server_stats(bucket);
		DROP INDEX idx_server_stats_bucket_activity;
		INSERT INTO server_stats(server_id,bucket,tcp_upload_bytes,active_connections,instance_started_at,created_at)
		VALUES(?,'2026-08-01T00:00:00Z',11,5,'2026-08-01T00:00:00Z','2026-08-01T00:00:00Z')`, cfg.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var current, old bool
	err := s.db.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM sqlite_master WHERE name='idx_server_stats_bucket_activity'),
		EXISTS(SELECT 1 FROM sqlite_master WHERE name='idx_server_stats_bucket')`).Scan(&current, &old)
	if err != nil || !current || old {
		t.Fatalf("indexes after migration: current %v, old %v, err %v", current, old, err)
	}
	bucket := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	points, err := s.ListServerStats(ctx, ListServerStatsOptions{From: bucket, To: bucket})
	if err != nil || len(points) != 1 || points[0].TCPUploadBytes != 11 || points[0].ActiveConnections != 5 {
		t.Fatalf("history after migration = %+v, err = %v", points, err)
	}
}
