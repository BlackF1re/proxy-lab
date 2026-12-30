package check

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestSpeedTunnelReuse(t *testing.T) {
	var requests atomic.Int32
	var peer string
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			peer = r.RemoteAddr
		} else if peer != r.RemoteAddr {
			t.Error("new connection for same proxy")
		}
		w.Write([]byte("abcd"))
	}))
	defer s.Close()
	c := s.Client()
	base := c.Transport.(*http.Transport)
	base.DisableKeepAlives = true
	session, closeIdle := speedSession(c)
	defer closeIdle()
	for range 2 {
		m, e := qualitySpeedDetailed(session, s.URL, 4, time.Second, t.Context())
		if e != nil || m.Bytes != 4 {
			t.Fatal(e, m)
		}
	}
	if !base.DisableKeepAlives || requests.Load() != 2 {
		t.Fatal("transport leak")
	}
}

type stalledSpeedBody struct{ ctx context.Context }

func (b stalledSpeedBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func TestSpeedStalledBody(t *testing.T) {
	c := &http.Client{Transport: qualityProbeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "speed.cloudflare.com" {
			return &http.Response{StatusCode: 200, ContentLength: 1024, Body: io.NopCloser(stalledSpeedBody{r.Context()})}, nil
		}
		h := http.Header{}
		h.Set("Content-Range", "bytes 0-1023/10485760")
		return &http.Response{StatusCode: 206, ContentLength: 1024, Header: h, Body: io.NopCloser(io.LimitReader(speedBody{}, 1024))}, nil
	})}
	a := sourceAudit{ctx: t.Context(), catalogWeb: true}
	var o qualityOutcome
	m, e := a.measureSpeed(c, "https://speed.cloudflare.com/__down?bytes=1024", 1024, time.Second, &o)
	if e != nil || m.Bytes != 1024 || o.speedFallback == "" {
		t.Fatal(e, m, o.speedFallback)
	}
}
func TestSingleBatchRollbackAndRecovery(t *testing.T) {
	db, e := sql.Open(labSQLiteDriver, filepath.Join(t.TempDir(), "one.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("CREATE TABLE test(n INTEGER)"); e != nil {
		t.Fatal(e)
	}
	b := newStorageBatch(db, time.Millisecond)
	defer b.close()
	for i := range 2 {
		_, err := storageWrite(b, db, t.Context(), func(tx *sql.Tx) (int, error) {
			if _, e := tx.Exec("INSERT INTO test VALUES(?)", i); e != nil {
				return 0, e
			}
			if i == 0 {
				return 0, context.Canceled
			}
			return i, nil
		})
		if (i == 0) != (err != nil) {
			t.Fatal(i, err)
		}
	}
	var n int
	if e = db.QueryRow("SELECT count(*) FROM test").Scan(&n); e != nil || n != 1 {
		t.Fatal(e, n)
	}
	wait, duration := b.latencyMS()
	if wait <= 0 || duration <= 0 || b.commits.Load() != 1 {
		t.Fatal(wait, duration)
	}
}
