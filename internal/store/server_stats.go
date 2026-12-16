package store

import (
	"context"
	"fmt"
	"time"
)

// ServerStats stores per-server, per-bucket traffic and health metrics.
type ServerStats struct {
	ID                 int64
	ServerID           int64
	Bucket             time.Time
	TCPUploadBytes     uint64
	TCPDownloadBytes   uint64
	UDPUploadBytes     uint64
	UDPDownloadBytes   uint64
	HTTPUploadBytes    uint64
	HTTPDownloadBytes  uint64
	TotalConnections   uint64
	ConnectionErrors   uint64
	TotalRequests      uint64
	RequestErrors      uint64
	ActiveConnections  int64
	HeartbeatLatencyMs int64
	HeartbeatHealthy   bool
	InstanceStartedAt  time.Time
	CreatedAt          time.Time
}

// ListServerStatsOptions controls which server_stats rows are returned and how
// they are aggregated.
type ListServerStatsOptions struct {
	ServerID int64
	From     time.Time
	To       time.Time
	Step     string // "minute", "hour", or "day"
}

// SaveServerStats commits a sample batch atomically. An exit may have been
// deleted between sampling and a retry, in which case its history is gone too.
func (s *Store) SaveServerStats(ctx context.Context, rows []ServerStats) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	insert, err := tx.PrepareContext(ctx, `INSERT INTO server_stats(
		server_id, bucket, tcp_upload_bytes, tcp_download_bytes, udp_upload_bytes, udp_download_bytes,
		http_upload_bytes, http_download_bytes, total_connections, connection_errors, total_requests,
		request_errors, active_connections, heartbeat_latency_ms, heartbeat_healthy, instance_started_at, created_at
	) SELECT id,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? FROM server_configs WHERE id=?`)
	if err != nil {
		return err
	}
	defer insert.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, r := range rows {
		_, err := insert.ExecContext(ctx, r.Bucket.UTC().Truncate(time.Minute).Format(time.RFC3339),
			r.TCPUploadBytes, r.TCPDownloadBytes, r.UDPUploadBytes, r.UDPDownloadBytes,
			r.HTTPUploadBytes, r.HTTPDownloadBytes, r.TotalConnections, r.ConnectionErrors,
			r.TotalRequests, r.RequestErrors, r.ActiveConnections, r.HeartbeatLatencyMs, boolInt(r.HeartbeatHealthy),
			r.InstanceStartedAt.UTC().Format(time.RFC3339Nano), now, r.ServerID)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Several samples can share an exit and minute after a restart. Traffic is
// additive, but each exit contributes only its highest gauge to a minute.
// Keep the indexed range available to both aggregates without copying all rows.
func statsQuery(serverID int64, from, to time.Time) (string, []any) {
	if to.IsZero() {
		to = time.Now()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	where := "bucket >= ? AND bucket <= ?"
	args := []any{from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)}
	if serverID != 0 {
		where += " AND server_id = ?"
		args = append(args, serverID)
	}
	return `WITH samples AS NOT MATERIALIZED (SELECT * FROM server_stats WHERE ` + where + `),
		exit_activity AS (
			SELECT bucket, MAX(active_connections) AS active FROM samples GROUP BY bucket, server_id
		), minute_activity AS (
			SELECT bucket, SUM(active) AS active FROM exit_activity GROUP BY bucket
		) `, args
}

// ListServerStats returns one combined point per UTC period in ascending order.
func (s *Store) ListServerStats(ctx context.Context, opts ListServerStatsOptions) ([]ServerStats, error) {
	period := "bucket"
	switch opts.Step {
	case "", "minute":
	case "hour":
		period = "substr(bucket,1,13) || ':00:00Z'"
	case "day":
		period = "substr(bucket,1,10) || 'T00:00:00Z'"
	default:
		return nil, fmt.Errorf("unsupported step: %q", opts.Step)
	}
	query, args := statsQuery(opts.ServerID, opts.From, opts.To)
	rows, err := s.db.QueryContext(ctx, query+`
		SELECT traffic.*, peaks.active FROM (
			SELECT `+period+` AS period,
				SUM(tcp_upload_bytes), SUM(tcp_download_bytes), SUM(udp_upload_bytes), SUM(udp_download_bytes),
				SUM(http_upload_bytes), SUM(http_download_bytes), SUM(total_connections), SUM(connection_errors),
				SUM(total_requests), SUM(request_errors),
				CAST(AVG(heartbeat_latency_ms) AS INTEGER), MAX(heartbeat_healthy)
			FROM samples GROUP BY period
		) AS traffic JOIN (
			SELECT `+period+` AS period, MAX(active) AS active FROM minute_activity GROUP BY period
		) AS peaks USING(period) ORDER BY period`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []ServerStats
	for rows.Next() {
		st := ServerStats{ServerID: opts.ServerID}
		var bucket string
		if err := rows.Scan(&bucket, &st.TCPUploadBytes, &st.TCPDownloadBytes, &st.UDPUploadBytes, &st.UDPDownloadBytes,
			&st.HTTPUploadBytes, &st.HTTPDownloadBytes, &st.TotalConnections, &st.ConnectionErrors, &st.TotalRequests,
			&st.RequestErrors, &st.HeartbeatLatencyMs, &st.HeartbeatHealthy, &st.ActiveConnections); err != nil {
			return nil, err
		}
		st.Bucket, err = time.Parse(time.RFC3339, bucket)
		if err != nil {
			return nil, err
		}
		points = append(points, st)
	}
	return points, rows.Err()
}

// ServerStatsSummary is a rolled-up view of server statistics over a range.
type ServerStatsSummary struct {
	UploadBytes           uint64  `json:"upload_bytes"`
	DownloadBytes         uint64  `json:"download_bytes"`
	AvgLatencyMs          int64   `json:"avg_latency_ms"`
	SuccessRate           float64 `json:"success_rate"`
	PeakActiveConnections int64   `json:"peak_active_connections"`
	TotalBuckets          int     `json:"total_buckets"`
	HealthyBuckets        int     `json:"healthy_buckets"`
}

// ServerStatsSummary returns aggregated statistics for a server over a time
// range. When from or to are zero, the last 24 hours are used.
func (s *Store) ServerStatsSummary(ctx context.Context, serverID int64, from, to time.Time) (ServerStatsSummary, error) {
	var sum ServerStatsSummary
	query, args := statsQuery(serverID, from, to)
	var totalConn, totalReq, connErr, reqErr uint64
	err := s.db.QueryRowContext(ctx, query+`
		SELECT
			COALESCE(SUM(tcp_upload_bytes + udp_upload_bytes + http_upload_bytes), 0),
			COALESCE(SUM(tcp_download_bytes + udp_download_bytes + http_download_bytes), 0),
			COALESCE(SUM(total_connections), 0),
			COALESCE(SUM(total_requests), 0),
			COALESCE(SUM(connection_errors), 0),
			COALESCE(SUM(request_errors), 0),
			COALESCE(CAST(AVG(heartbeat_latency_ms) AS INTEGER), 0),
			COALESCE((SELECT MAX(active) FROM minute_activity), 0),
			COUNT(DISTINCT bucket),
			COUNT(DISTINCT CASE WHEN heartbeat_healthy THEN bucket END)
		FROM samples`, args...,
	).Scan(
		&sum.UploadBytes, &sum.DownloadBytes,
		&totalConn, &totalReq, &connErr, &reqErr,
		&sum.AvgLatencyMs, &sum.PeakActiveConnections,
		&sum.TotalBuckets, &sum.HealthyBuckets,
	)
	if err != nil {
		return sum, err
	}

	denom := totalConn + totalReq
	if denom == 0 {
		sum.SuccessRate = 1
	} else {
		numer := int64(totalConn + totalReq - connErr - reqErr)
		if numer < 0 {
			numer = 0
		}
		sum.SuccessRate = float64(numer) / float64(denom)
	}
	return sum, nil
}

// PruneServerStats deletes buckets older than the given retention duration and
// returns the number of rows removed.
func (s *Store) PruneServerStats(ctx context.Context, retention time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-retention).Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `DELETE FROM server_stats WHERE bucket < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
