package check

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"
)

type speedBody struct{}

func TestCatalogSpeedRangeFallback(t *testing.T) {
	for _, mode := range []string{"ok", "ignored", "wrong", "short", "partial-primary", "success"} {
		calls := 0
		c := &http.Client{Transport: qualityProbeTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			status, n := 403, int64(0)
			h := http.Header{}
			if calls == 1 {
				if mode == "partial-primary" {
					status, n = 200, 500
				}
				if mode == "success" {
					status, n = 200, 1024
				}
			} else {
				if r.URL.Host != "fsn1-speed.hetzner.com" || r.Header.Get("Range") != "bytes=0-1023" {
					t.Fatal("bad range")
				}
				status, n = 206, 1024
				h.Set("Content-Range", "bytes 0-1023/104857600")
				if mode == "ignored" {
					status = 200
				}
				if mode == "wrong" {
					h.Set("Content-Range", "bytes 1-1024/104857600")
				}
				if mode == "short" {
					n--
				}
			}
			return &http.Response{StatusCode: status, Header: h, ContentLength: -1, Body: io.NopCloser(io.LimitReader(speedBody{}, n))}, nil
		})}
		a := sourceAudit{ctx: t.Context(), catalogWeb: true}
		var o qualityOutcome
		m, e := a.measureSpeed(c, "https://speed.cloudflare.com/__down?bytes=1024", 1024, time.Second, &o)
		if (e == nil) != (mode == "ok" || mode == "success") || e == nil && (m.Bytes != 1024 || m.BodyMbps <= 0) {
			t.Fatal(mode, e, m)
		}
		if mode == "partial-primary" || mode == "success" {
			if calls != 1 {
				t.Fatal(mode, calls)
			}
		} else if calls != 2 || o.speedFallback != "forbidden" {
			t.Fatal(mode, calls, o.speedFallback)
		}
	}
}

func (speedBody) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestCloudflareSpeedLimitsIndividualRequests(t *testing.T) {
	for _, truncate := range []bool{false, true} {
		var sizes []int64
		client := &http.Client{Transport: qualityProbeTransport(func(r *http.Request) (*http.Response, error) {
			n, err := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
			if err != nil {
				return nil, err
			}
			sizes = append(sizes, n)
			length := n
			if truncate && len(sizes) == 3 {
				length--
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: n,
				Body:          io.NopCloser(io.LimitReader(speedBody{}, length)),
			}, nil
		})}
		m, err := qualitySpeedDetailed(client, "https://speed.cloudflare.com/__down?bytes=16777216", 16<<20, time.Second)
		if !slices.Equal(sizes, []int64{10 << 20, 5 << 20, 1 << 20}) {
			t.Fatalf("unexpected request sizes %v", sizes)
		}
		if truncate && (err == nil || m.BodyMbps != 0 || m.Bytes != 16<<20-1) {
			t.Fatalf("truncated download got %+v, %v", m, err)
		}
		if !truncate && (err != nil || m.BodyMbps <= 0 || m.Bytes != 16<<20) {
			t.Fatalf("complete download got %+v, %v", m, err)
		}
	}
}

func TestPrimarySpeedSelection(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		initialMbps, confirmMbps float64
		initialMS                int64
		wantConfirmation         bool
		failConfirmation         bool
	}{
		{"short below threshold recovers", 19, 35, 1900, true, false},
		{"short burst drops below threshold", 75, 12, 550, true, false},
		{"long transfer alone", 13, 0, 3100, false, false},
		{"long borderline transfer", 19, 23, 2300, true, false},
		{"incomplete confirmation", 35, 0, 1200, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const endpoint = "https://speed.cloudflare.com/__down"
			q := qualitySettings{LargeURL: sizedQualityURL(endpoint, 5), LargeMiB: 5, ConfirmMiB: 16, MinMbps: 20}
			var calls int
			initial, confirmation, err := q.primarySpeed(func(target string, n int64) (speedDetails, error) {
				calls++
				switch calls {
				case 1:
					if target != endpoint+"?bytes=5242880" || n != 5<<20 {
						t.Fatalf("unexpected initial download: %s, %d", target, n)
					}
					return speedDetails{BodyMbps: tc.initialMbps, BodyMS: tc.initialMS, Bytes: n}, nil
				case 2:
					confirmTarget, confirmBytes := endpoint+"?bytes=16777216", int64(16<<20)
					if tc.initialMS >= 2000 {
						confirmTarget, confirmBytes = endpoint+"?bytes=5242880", 5<<20
					}
					if target != confirmTarget || n != confirmBytes {
						t.Fatalf("unexpected confirmation: %s, %d", target, n)
					}
					if tc.failConfirmation {
						return speedDetails{Bytes: n / 2}, errors.New("incomplete payload")
					}
					return speedDetails{BodyMbps: tc.confirmMbps, Bytes: n}, nil
				default:
					t.Fatal("unexpected download")
					return speedDetails{}, nil
				}
			})
			if initial.BodyMbps != tc.initialMbps || (confirmation != nil) != tc.wantConfirmation || (err != nil) != tc.failConfirmation {
				t.Fatalf("initial %+v, confirmation %+v, error %v", initial, confirmation, err)
			}
			if confirmation != nil && confirmation.BodyMbps != tc.confirmMbps {
				t.Fatalf("confirmation rate: %g, want %g", confirmation.BodyMbps, tc.confirmMbps)
			}
		})
	}
}

func TestSpeedBodyThroughputOnPacedConnection(t *testing.T) {
	const chunk = 32 << 10
	const chunks = 12
	const interval = 25 * time.Millisecond
	const payload = chunk * chunks
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(payload))
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		tick := time.NewTicker(interval)
		defer tick.Stop()
		data := make([]byte, chunk)
		for range chunks {
			select {
			case <-r.Context().Done():
				return
			case <-tick.C:
			}
			if _, err := w.Write(data); err != nil {
				return
			}
		}
	}))
	defer origin.Close()
	m, err := qualitySpeedDetailed(origin.Client(), origin.URL, payload, 3*time.Second, t.Context())
	want := float64(chunk*8) / interval.Seconds() / 1e6
	if err != nil || m.Bytes != payload || m.BodyMbps < want*0.75 || m.BodyMbps > want*1.25 {
		t.Fatalf("expected approximately %.2f Mbps, measured %+v, error %v", want, m, err)
	}
}
