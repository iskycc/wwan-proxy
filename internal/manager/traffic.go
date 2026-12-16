package manager

import (
	"context"
	"time"

	"wwan-proxy/internal/traffic"
)

func (m *Manager) flushTraffic(ctx context.Context, now time.Time) {
	if m.traffic == nil {
		return
	}
	m.trafficMu.Lock()
	defer m.trafficMu.Unlock()
	for key, delta := range m.traffic.Drain(now) {
		m.pendingTraffic[key] = m.pendingTraffic[key].Add(delta)
	}
	cutoff := traffic.EarliestHour(now)
	for key := range m.pendingTraffic {
		if key.Hour < cutoff {
			delete(m.pendingTraffic, key)
		}
	}
	if err := m.store.SaveTraffic(ctx, m.pendingTraffic); err != nil {
		m.log.Warn("failed to save traffic usage; retaining samples for retry", "rows", len(m.pendingTraffic), "error", err)
		return
	}
	clear(m.pendingTraffic)
}

func (c *statsCollector) pruneTraffic(ctx context.Context, now time.Time) {
	if err := c.m.store.PruneTraffic(ctx, now); err != nil {
		c.log.Warn("failed to prune traffic usage", "error", err)
	}
}
