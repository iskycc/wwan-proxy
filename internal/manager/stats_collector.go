package manager

import (
	"context"
	"log/slog"
	"time"

	"wwan-proxy/internal/httpproxy"
	"wwan-proxy/internal/socks5"
	"wwan-proxy/internal/store"
)

const statsRetention = 7 * 24 * time.Hour

// counterSnapshot captures the cumulative counters for a single server at a
// specific point in time, used to compute per-minute deltas.
type counterSnapshot struct {
	startedAt   time.Time
	metrics     socks5.MetricsSnapshot
	httpMetrics httpproxy.MetricsSnapshot
}

// statsCollector records per-minute server statistics by diffing cumulative
// counter snapshots from each server and persisting the deltas.
type statsCollector struct {
	m       *Manager
	log     *slog.Logger
	last    map[int64]counterSnapshot // last committed counters per server
	pending []statsBatch
	prune   time.Time
}

type statsSample struct {
	serverID int64
	counters counterSnapshot
	healthy  bool
	latency  int64
}

type statsBatch struct {
	bucket  time.Time
	samples []statsSample
}

func (m *Manager) startStatsCollector() {
	ctx, cancel := context.WithCancel(m.ctx)
	m.statsCancel = cancel
	c := &statsCollector{
		m:     m,
		log:   m.log.With("component", "stats_collector"),
		last:  make(map[int64]counterSnapshot),
		prune: time.Now().UTC(),
	}
	m.statsWG.Add(1)
	go func() {
		defer m.statsWG.Done()
		c.run(ctx)
	}()
}

func (c *statsCollector) run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	trafficTicker := time.NewTicker(15 * time.Second)
	defer trafficTicker.Stop()
	c.pruneTraffic(ctx, time.Now())
	c.collect(ctx, time.Now())
	for {
		select {
		case <-ctx.Done():
			if len(c.pending) != 0 {
				flushCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				c.flush(flushCtx, time.Now())
				cancel()
			}
			return
		case <-ticker.C:
			c.collect(ctx, time.Now())
		case <-trafficTicker.C:
			c.m.flushTraffic(ctx, time.Now())
		}
	}
}

func (c *statsCollector) collect(ctx context.Context, now time.Time) {
	snapshots := c.m.Snapshots()
	if len(snapshots) > 0 {
		heartbeats, err := c.m.store.ListHeartbeats(ctx)
		if err != nil {
			c.log.Warn("failed to load heartbeats for stats collection", "error", err)
		}
		batch := statsBatch{bucket: now.UTC().Truncate(time.Minute), samples: make([]statsSample, 0, len(snapshots))}
		for _, snap := range snapshots {
			hb := heartbeats[snap.ID]
			batch.samples = append(batch.samples, statsSample{
				serverID: snap.ID, healthy: hb.Healthy, latency: hb.LatencyMS,
				counters: counterSnapshot{startedAt: snap.StartedAt, metrics: snap.Metrics, httpMetrics: snap.HTTPMetrics},
			})
		}
		c.pending = append(c.pending, batch)
	}
	c.flush(ctx, now)

	if now.Sub(c.prune) >= time.Hour {
		c.pruneTraffic(ctx, now)
		n, err := c.m.store.PruneServerStats(ctx, statsRetention)
		if err != nil {
			c.log.Warn("failed to prune server stats", "error", err)
		} else {
			c.log.Info("pruned server stats", "rows", n)
		}
		settings, settingsErr := c.m.store.SystemSettings(ctx)
		if settingsErr != nil {
			c.log.Warn("failed to load retention settings", "error", settingsErr)
		} else {
			retention := time.Duration(settings.LogRetentionDays) * 24 * time.Hour
			if err := c.m.store.PruneLogs(ctx, now.Add(-retention)); err != nil {
				c.log.Warn("failed to prune event logs", "error", err)
			}
			if n, err := c.m.store.PruneVohiveEvents(ctx, retention); err != nil {
				c.log.Warn("failed to prune Vohive events", "error", err)
			} else {
				c.log.Info("pruned Vohive events", "rows", n)
			}
		}
		c.prune = now
	}
}

// Replay samples in order so each delta retains its original minute. A failed
// write leaves both the batch and its baseline intact for the next attempt.
func (c *statsCollector) flush(ctx context.Context, now time.Time) {
	cutoff := now.Add(-statsRetention)
	for len(c.pending) > 0 {
		batch := c.pending[0]
		if !batch.bucket.Before(cutoff) {
			rows := make([]store.ServerStats, 0, len(batch.samples))
			for _, sample := range batch.samples {
				cur := sample.counters
				active := cur.metrics.ActiveConnections + cur.httpMetrics.ActiveRequests
				row := computeStatsDelta(sample.serverID, cur, c.last[sample.serverID], active, sample.healthy, sample.latency)
				row.Bucket, row.InstanceStartedAt = batch.bucket, cur.startedAt
				rows = append(rows, row)
			}
			if err := c.m.store.SaveServerStats(ctx, rows); err != nil {
				c.log.Warn("failed to save server stats; retaining samples for retry", "bucket", batch.bucket, "pending_minutes", len(c.pending), "error", err)
				return
			}
		}
		// Expired samples are also consumed so old traffic cannot be assigned
		// to the first minute still inside the retention window.
		for _, sample := range batch.samples {
			c.last[sample.serverID] = sample.counters
		}
		c.pending[0] = statsBatch{}
		c.pending = c.pending[1:]
	}
}

// computeStatsDelta returns a store.ServerStats row representing the delta
// between the current and previous counter snapshots for a server.
func computeStatsDelta(serverID int64, cur, prev counterSnapshot, active int64, healthy bool, latency int64) store.ServerStats {
	return store.ServerStats{
		ServerID:           serverID,
		TCPUploadBytes:     subOrCurrent(cur.metrics.TCPUploadBytes, prev.metrics.TCPUploadBytes),
		TCPDownloadBytes:   subOrCurrent(cur.metrics.TCPDownloadBytes, prev.metrics.TCPDownloadBytes),
		UDPUploadBytes:     subOrCurrent(cur.metrics.UDPUploadBytes, prev.metrics.UDPUploadBytes),
		UDPDownloadBytes:   subOrCurrent(cur.metrics.UDPDownloadBytes, prev.metrics.UDPDownloadBytes),
		HTTPUploadBytes:    subOrCurrent(cur.httpMetrics.UploadBytes, prev.httpMetrics.UploadBytes),
		HTTPDownloadBytes:  subOrCurrent(cur.httpMetrics.DownloadBytes, prev.httpMetrics.DownloadBytes),
		TotalConnections:   subOrCurrent(cur.metrics.TotalConnections, prev.metrics.TotalConnections),
		ConnectionErrors:   subOrCurrent(cur.metrics.ConnectionErrors, prev.metrics.ConnectionErrors),
		TotalRequests:      subOrCurrent(cur.httpMetrics.TotalRequests, prev.httpMetrics.TotalRequests),
		RequestErrors:      subOrCurrent(cur.httpMetrics.RequestErrors, prev.httpMetrics.RequestErrors),
		ActiveConnections:  active,
		HeartbeatLatencyMs: latency,
		HeartbeatHealthy:   healthy,
	}
}

// subOrCurrent returns cur - prev, or cur if prev is greater (e.g. due to a
// counter reset or server restart).
func subOrCurrent(cur, prev uint64) uint64 {
	if cur < prev {
		return cur
	}
	return cur - prev
}
