package webui

import (
	"net/http"
	"strconv"
	"time"

	"wwan-proxy/internal/traffic"
)

func (s *Server) trafficRanking(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var group traffic.Group
	switch query.Get("group") {
	case "", "source":
		group = traffic.Source
	case "destination":
		group = traffic.Destination
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择来源 IP 或目标网站"})
		return
	}

	var duration time.Duration
	switch query.Get("range") {
	case "hour":
		duration = time.Hour
	case "", "24h":
		duration = 24 * time.Hour
	case "7d":
		duration = traffic.Retention
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择本小时、最近 24 小时或最近 7 天"})
		return
	}

	var serverID int64
	if raw := query.Get("server_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "出口编号无效"})
			return
		}
		serverID = id
	}
	now := time.Now()
	result, err := s.store.RankTraffic(r.Context(), group, serverID,
		traffic.Hour(now.Add(time.Hour-duration)), traffic.Hour(now))
	if err != nil {
		s.internalError(w, r, "rank traffic usage", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
