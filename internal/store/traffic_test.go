package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"wwan-proxy/internal/traffic"
)

func TestTrafficRankingMergesHoursAndOutlets(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	defer s.Close()
	first := testServer("first", "127.0.0.1:11510")
	second := testServer("second", "127.0.0.1:11511")
	if err := s.SaveServer(ctx, &first); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveServer(ctx, &second); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	hour := traffic.Hour(now)
	host := traffic.Host("news.example.test")
	usage := map[traffic.Key]traffic.Bytes{
		{Hour: hour, ServerID: first.ID, Group: traffic.Destination, Label: host}:                              {Upload: 10, Download: 20},
		{Hour: hour - 3600, ServerID: second.ID, Group: traffic.Destination, Label: host}:                      {Download: 30},
		{Hour: hour, ServerID: first.ID, Group: traffic.Source, Label: traffic.Host("192.0.2.15")}:             {Upload: 10, Download: 20},
		{Hour: hour, ServerID: second.ID + 1, Group: traffic.Destination, Label: host}:                         {Download: 100},
		{Hour: traffic.EarliestHour(now) - 3600, ServerID: second.ID, Group: traffic.Destination, Label: host}: {Upload: 1000},
	}
	if err := s.SaveTraffic(ctx, usage); err != nil {
		t.Fatal(err)
	}
	// Add a second batch to the existing hour and leave more than 50 labels
	// outside the displayed rows.
	usage = map[traffic.Key]traffic.Bytes{
		{Hour: hour, ServerID: first.ID, Group: traffic.Destination, Label: host}: {Upload: 2},
		{Hour: hour, ServerID: first.ID, Group: traffic.Destination}:              {Download: 1},
	}
	for i := 0; i < 52; i++ {
		name := traffic.Host(fmt.Sprintf("site-%d.example.test", i))
		usage[traffic.Key{Hour: hour, ServerID: second.ID, Group: traffic.Destination, Label: name}] = traffic.Bytes{Download: 1}
	}
	if err := s.SaveTraffic(ctx, usage); err != nil {
		t.Fatal(err)
	}
	check := func(serverID int64, from int64, want traffic.Bytes, wantRows int) TrafficRanking {
		t.Helper()
		rank, err := s.RankTraffic(ctx, traffic.Destination, serverID, from, hour)
		if err != nil || rank.Total != want || len(rank.Rows) != wantRows ||
			rank.Rows[0].Label != host.String() || !rank.Other {
			t.Fatalf("rank = %+v, err = %v", rank, err)
		}
		return rank
	}
	all := check(0, hour-3600, traffic.Bytes{Upload: 12, Download: 103}, 50)
	if all.Entries != 54 || all.Rows[0].Download != 50 {
		t.Fatalf("wrong full-range ranking: %+v", all)
	}
	check(first.ID, hour, traffic.Bytes{Upload: 12, Download: 21}, 2)
	if err := s.PruneTraffic(ctx, now); err != nil {
		t.Fatal(err)
	}
	check(0, hour-int64(traffic.Retention.Seconds()), all.Total, 50)
	if err := s.DeleteServer(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	check(0, hour-3600, traffic.Bytes{Upload: 12, Download: 21}, 2)
}

func TestTrafficRankingUsesSeparateConnection(t *testing.T) {
	s := openTestStore(t)
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cfg := testServer("traffic-read", "127.0.0.1:11512")
	if err := s.SaveServer(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	hour := traffic.Hour(time.Now())
	delta := traffic.Bytes{Upload: 2048}
	key := traffic.Key{Hour: hour, ServerID: cfg.ID, Group: traffic.Source, Label: traffic.Host("192.0.2.10")}
	if err := s.SaveTraffic(ctx, map[traffic.Key]traffic.Bytes{key: delta}); err != nil {
		t.Fatal(err)
	}
	primary, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()

	rank, err := s.RankTraffic(ctx, traffic.Source, cfg.ID, hour, hour)
	if err != nil || rank.Total != delta || len(rank.Rows) != 1 || rank.Rows[0].Label != key.Label.String() {
		t.Fatalf("rank while the primary connection is in use: %+v, err = %v", rank, err)
	}
}
