package check

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type qualityTargetResult struct {
	URL    string `json:"url"`
	OK     bool   `json:"ok"`
	MS     int64  `json:"ms"`
	Reason string `json:"reason,omitempty"`
}
type speedDetails struct {
	TotalMbps float64 `json:"total_mbps"`
	BodyMbps float64 `json:"body_mbps"`
	HeaderMS int64 `json:"header_ms"`
	BodyMS int64 `json:"body_ms"`
	Bytes int64 `json:"bytes"`
}

func qualityError(e error) string {
	if e == nil {
		return ""
	}
	s := strings.ToLower(e.Error())
	switch {
	case strings.Contains(s, "marker"):
		return "marker_mismatch"
	case strings.Contains(s, "hash"):
		return "hash_mismatch"
	case strings.Contains(s, "timeout") || strings.Contains(s, "deadline"):
		return "timeout"
	case strings.Contains(s, "certificate") || strings.Contains(s, "tls"):
		return "tls"
	case strings.Contains(s, "status") || strings.Contains(s, "response"):
		return "http_response"
	case strings.Contains(s, "incomplete") || strings.Contains(s, "payload"):
		return "incomplete_body"
	case strings.Contains(s, "configuration"):
		return "invalid_config"
	default:
		return "connection_or_io"
	}
}
func qualitySpeedDetailed(c *http.Client, target string, size int64, timeout time.Duration, contexts ...context.Context) (speedDetails, error) {
	var m speedDetails
	start := time.Now()
	r, e := qualityRequest(c, target, timeout, contexts...)
	if e != nil {
		return m, e
	}
	defer r.Body.Close()
	headers := time.Now()
	m.HeaderMS = headers.Sub(start).Milliseconds()
	if r.StatusCode != 200 || (r.ContentLength >= 0 && r.ContentLength != size) || (r.Header.Get("Content-Encoding") != "" && r.Header.Get("Content-Encoding") != "identity") {
		return m, fmt.Errorf("unexpected speed response")
	}
	n, e := io.Copy(io.Discard, io.LimitReader(r.Body, size+1))
	m.Bytes=n
	if e != nil {
		return m, e
	}
	if n != size {
		return m, fmt.Errorf("incomplete speed payload")
	}
	end := time.Now()
	m.BodyMS=end.Sub(headers).Milliseconds()
	m.TotalMbps = float64(n) * 8 / end.Sub(start).Seconds() / 1e6
	m.BodyMbps = float64(n) * 8 / max(end.Sub(headers).Seconds(), 0.000001) / 1e6
	return m, nil
}
