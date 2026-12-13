package check

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestPrimarySpeedSelection(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		initialMbps, confirmMbps float64
		initialMS                int64
		wantConfirmation        bool
		failConfirmation        bool
	}{
		{"short below threshold recovers", 19, 35, 1900, true, false},
		{"short burst drops below threshold", 75, 12, 550, true, false},
		{"long transfer alone", 13, 0, 3100, false, false},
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
					if target != endpoint+"?bytes=16777216" || n != 16<<20 {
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
