package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"wwan-proxy/internal/config"
	"wwan-proxy/internal/store"
	"wwan-proxy/internal/traffic"
)

func TestTrafficRankingAPI(t *testing.T) {
	ts, st, client := newTestServer(t)
	ctx := context.Background()
	cfg := config.Server{Name: "usage-test", Listen: "127.0.0.1:11217", Interface: "lo", Auth: config.Auth{Method: "none"}}
	if err := st.SaveServer(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	hour := traffic.Hour(time.Now())
	usage := map[traffic.Key]traffic.Bytes{
		{Hour: hour, ServerID: cfg.ID, Group: traffic.Source, Label: traffic.Host("2001:db8::a")}:       {Upload: 9, Download: 21},
		{Hour: hour, ServerID: cfg.ID, Group: traffic.Destination, Label: traffic.Host("Example.Test")}: {Upload: 9, Download: 21},
	}
	if err := st.SaveTraffic(ctx, usage); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		group, label string
	}{
		{"source", "2001:db8::a"},
		{"destination", "example.test"},
	} {
		resp, err := client.Get(fmt.Sprintf("%s/api/traffic?group=%s&range=24h&server_id=%d", ts.URL, tc.group, cfg.ID))
		if err != nil {
			t.Fatal(err)
		}
		var data store.TrafficRanking
		err = json.NewDecoder(resp.Body).Decode(&data)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || len(data.Rows) != 1 ||
			data.Rows[0].Label != tc.label || data.Total != (traffic.Bytes{Upload: 9, Download: 21}) {
			t.Fatalf("%s: status=%d ranking=%+v err=%v", tc.group, resp.StatusCode, data, err)
		}
	}
	resp, err := ts.Client().Get(ts.URL + "/api/traffic")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", resp.StatusCode)
	}
	for _, query := range []string{"group=port", "range=30d", "server_id=0"} {
		resp, err := client.Get(ts.URL + "/api/traffic?" + query)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d", query, resp.StatusCode)
		}
	}
}
