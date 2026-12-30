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
	case strings.Contains(s, "unexpected speed http status: 429"):
		return "rate_limited"
	case strings.Contains(s, "unexpected speed http status: 403"):
		return "forbidden"
	case strings.Contains(s, "speed range response"):
		return "range_rejected"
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
	return speedBodyTransfer(r, headers, headerTime, size)
}

func speedBodyTransfer(r *http.Response, headers time.Time, headerTime time.Duration, size int64) (time.Duration, time.Duration, int64, error) {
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

// Reuse a connection only within the speed test of a single proxy.
type speedSessionTransport struct{ base *http.Transport }

func (t speedSessionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Close = false
	return t.base.RoundTrip(r)
}
func speedSession(c *http.Client) (*http.Client, func()) {
	base, ok := c.Transport.(*http.Transport)
	if !ok {
		return c, func() {}
	}
	t := base.Clone()
	t.DisableKeepAlives = false
	t.MaxIdleConns = 2
	t.MaxIdleConnsPerHost = 1
	t.IdleConnTimeout = 20 * time.Second
	cc := *c
	cc.Transport = speedSessionTransport{t}
	return &cc, t.CloseIdleConnections
}

// Keep a reserve for fallback until data actually starts, including
// endpoints that send headers and then stall.
type speedFirstByte struct {
	io.ReadCloser
	timer *time.Timer
}

func (b *speedFirstByte) Read(p []byte) (int, error) {
	n, e := b.ReadCloser.Read(p)
	if n > 0 && b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	return n, e
}

type speedHeaderGuard struct {
	base  http.RoundTripper
	timer *time.Timer
}

func (g speedHeaderGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := g.base.RoundTrip(req)
	if err == nil && resp != nil && resp.StatusCode == http.StatusOK && resp.Body != nil {
		resp.Body = &speedFirstByte{resp.Body, g.timer}
	} else {
		g.timer.Stop()
	}
	return resp, err
}

// Keep the same proxy, byte budget and deadline. Never retry a slow score.
func (a *sourceAudit) measureSpeed(c *http.Client, target string, size int64, timeout time.Duration, o *qualityOutcome) (speedDetails, error) {
	u, e := url.Parse(target)
	if !a.catalogWeb || e != nil || !isCloudflareSpeedURL(u) || size <= 0 || size > 100<<20 {
		return qualitySpeedDetailed(c, target, size, timeout, a.ctx)
	}
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	defer cancel()
	if o.speedFallback == "" {
		primary, stop := context.WithCancel(ctx)
		cc := *c
		base := cc.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		timer := time.AfterFunc(min(timeout/3, 4*time.Second), stop)
		cc.Transport = speedHeaderGuard{base, timer}
		m, err := qualitySpeedDetailed(&cc, target, size, timeout, primary)
		timer.Stop()
		interrupted := primary.Err() != nil
		stop()
		if err == nil || m.Bytes != 0 || ctx.Err() != nil {
			return m, err
		}
		o.speedFallback = qualityError(err)
		if interrupted {
			o.speedFallback = "header_timeout"
		}
	}
	// The range service has a 10 MiB object. Count all bytes across
	// bounded requests, including the last partial confirmation chunk.
	var m speedDetails
	var elapsed time.Duration
	start := time.Now()
	for m.Bytes < size {
		part := min(size-m.Bytes, int64(10<<20))
		header, body, n, err := speedRange(ctx, c, part, timeout)
		if m.Bytes == 0 {
			m.HeaderMS = header.Milliseconds()
		}
		m.Bytes += n
		if err != nil {
			return m, err
		}
		elapsed += body
	}
	m.BodyMS = elapsed.Milliseconds()
	m.BodyMbps = float64(m.Bytes) * 8 / max(elapsed.Seconds(), 0.000001) / 1e6
	m.TotalMbps = float64(m.Bytes) * 8 / max(time.Since(start).Seconds(), 0.000001) / 1e6
	return m, nil
}
func speedRange(ctx context.Context, c *http.Client, size int64, timeout time.Duration) (time.Duration, time.Duration, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://cachefly.cachefly.net/10mb.test", nil)
	if err != nil {
		return 0, 0, 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", size-1))
	req.Header.Set("Accept-Encoding", "identity")
	req.Close = true
	cc := *c
	cc.Timeout = timeout
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start := time.Now()
	r, err := cc.Do(req)
	if err != nil {
		return 0, 0, 0, err
	}
	defer r.Body.Close()
	headers := time.Now()
	if r.StatusCode != http.StatusPartialContent || r.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/10485760", size-1) {
		return 0, 0, 0, fmt.Errorf("unexpected speed range response")
	}
	return speedBodyTransfer(r, headers, headers.Sub(start), size)
}
