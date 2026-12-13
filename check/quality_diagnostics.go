package check

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	BodyMbps  float64 `json:"body_mbps"`
	HeaderMS  int64   `json:"header_ms"`
	BodyMS    int64   `json:"body_ms"`
	Bytes     int64   `json:"bytes"`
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
	if size <= 0 {
		return speedDetails{}, fmt.Errorf("invalid speed payload size")
	}
	// The public Cloudflare endpoint can reject larger individual downloads.
	const maxCloudflareRequest = 10 << 20
	requestSize := size
	u, err := url.Parse(target)
	if err == nil && isCloudflareSpeedURL(u) {
		requestSize = min(requestSize, maxCloudflareRequest)
	}
	parent := context.Background()
	if len(contexts) > 0 && contexts[0] != nil {
		parent = contexts[0]
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	var m speedDetails
	var bodyTime time.Duration
	start := time.Now()
	for remaining := size; remaining > 0; {
		n := min(requestSize, remaining)
		requestURL := target
		if requestSize < size {
			if remaining < requestSize {
				n = min(n, 5<<20)
			}
			requestURL = cloudflareDownloadURL(*u, n)
		}
		headerTime, transferTime, received, err := speedTransfer(ctx, c, requestURL, n, timeout)
		if remaining == size {
			m.HeaderMS = headerTime.Milliseconds()
		}
		m.Bytes += received
		if err != nil {
			return m, err
		}
		bodyTime += transferTime
		remaining -= n
	}
	m.BodyMS = bodyTime.Milliseconds()
	m.TotalMbps = float64(m.Bytes) * 8 / max(time.Since(start).Seconds(), 0.000001) / 1e6
	m.BodyMbps = float64(m.Bytes) * 8 / max(bodyTime.Seconds(), 0.000001) / 1e6
	return m, nil
}

func speedTransfer(ctx context.Context, c *http.Client, target string, size int64, timeout time.Duration) (time.Duration, time.Duration, int64, error) {
	start := time.Now()
	r, e := qualityRequest(c, target, timeout, ctx)
	if e != nil {
		return 0, 0, 0, e
	}
	defer r.Body.Close()
	headers := time.Now()
	headerTime := headers.Sub(start)
	if r.StatusCode != http.StatusOK {
		return headerTime, 0, 0, fmt.Errorf("unexpected speed HTTP status: %d", r.StatusCode)
	}
	if (r.ContentLength >= 0 && r.ContentLength != size) || (r.Header.Get("Content-Encoding") != "" && r.Header.Get("Content-Encoding") != "identity") {
		return headerTime, 0, 0, fmt.Errorf("unexpected speed response")
	}
	n, e := io.Copy(io.Discard, io.LimitReader(r.Body, size+1))
	if e != nil {
		return headerTime, 0, n, e
	}
	if n != size {
		return headerTime, 0, n, fmt.Errorf("incomplete speed payload")
	}
	return headerTime, time.Since(headers), n, nil
}
