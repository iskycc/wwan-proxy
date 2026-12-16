package store

import (
	"context"
	"time"

	"wwan-proxy/internal/traffic"
)

// SaveTraffic applies a batch atomically and ignores outlets deleted since
// sampling. Each accumulated delta can be retried if the transaction fails.
func (s *Store) SaveTraffic(ctx context.Context, usage map[traffic.Key]traffic.Bytes) error {
	if len(usage) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO traffic_usage(server_id,hour,dimension,label,upload_bytes,download_bytes)
		SELECT id,?,?,?,?,? FROM server_configs WHERE id=?
		ON CONFLICT(server_id,hour,dimension,label) DO UPDATE SET
			upload_bytes=traffic_usage.upload_bytes+excluded.upload_bytes,
			download_bytes=traffic_usage.download_bytes+excluded.download_bytes`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for key, delta := range usage {
		if _, err := stmt.ExecContext(ctx, key.Hour, key.Group, key.Label.String(), delta.Upload, delta.Download, key.ServerID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type TrafficRank struct {
	Label string `json:"label"`
	traffic.Bytes
}

type TrafficRanking struct {
	Rows    []TrafficRank `json:"rows"`
	Total   traffic.Bytes `json:"total"`
	Entries int           `json:"entries"`
	Other   bool          `json:"other"`
}

// RankTraffic returns the largest 50 rows and totals over the entire requested
// set, including labels beyond the display limit.
func (s *Store) RankTraffic(ctx context.Context, group traffic.Group, serverID, fromHour, toHour int64) (TrafficRanking, error) {
	ranking := TrafficRanking{Rows: make([]TrafficRank, 0)}
	where := "hour BETWEEN ? AND ? AND dimension = ?"
	args := []any{fromHour, toHour, group}
	if serverID != 0 {
		where += " AND server_id = ?"
		args = append(args, serverID)
	}
	rows, err := s.trafficReader.QueryContext(ctx, `WITH ranked AS (
		SELECT label, SUM(upload_bytes) AS upload, SUM(download_bytes) AS download
		FROM traffic_usage WHERE `+where+` GROUP BY label
	) SELECT label, upload, download, SUM(upload) OVER (), SUM(download) OVER (),
		COUNT(*) OVER (), MAX(label = '') OVER ()
	FROM ranked ORDER BY upload + download DESC, label ASC LIMIT 50`, args...)
	if err != nil {
		return ranking, err
	}
	defer rows.Close()
	for rows.Next() {
		var row TrafficRank
		if err := rows.Scan(&row.Label, &row.Upload, &row.Download, &ranking.Total.Upload, &ranking.Total.Download,
			&ranking.Entries, &ranking.Other); err != nil {
			return ranking, err
		}
		ranking.Rows = append(ranking.Rows, row)
	}
	return ranking, rows.Err()
}

func (s *Store) PruneTraffic(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM traffic_usage WHERE hour < ?", traffic.EarliestHour(now))
	return err
}
