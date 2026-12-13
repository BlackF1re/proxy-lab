package proxies

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestSubscriptionSizeLimit(t *testing.T) {
	previous := config.GlobalConfig.SubUrlsReTry
	config.GlobalConfig.SubUrlsReTry = 1
	t.Cleanup(func() { config.GlobalConfig.SubUrlsReTry = previous })

	for _, kind := range []string{"at limit", "content length", "chunked"} {
		t.Run(kind, func(t *testing.T) {
			size := maxSubscriptionBytes
			if kind != "at limit" {
				size++
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				switch kind {
				case "content length":
					w.Header().Set("Content-Length", "4194305")
					w.WriteHeader(http.StatusOK)
					return
				case "chunked":
					w.(http.Flusher).Flush()
				}
				_, _ = w.Write(bytes.Repeat([]byte("x"), size))
			}))
			defer server.Close()

			result, err := GetDateFromSubs(server.URL)
			if kind == "at limit" {
				if err != nil || len(result) != size {
					t.Fatalf("at limit: got %d bytes, error %v", len(result), err)
				}
			} else if !errors.Is(err, errSubscriptionTooLarge) || result != nil {
				t.Fatalf("over limit: got %d bytes, error %v", len(result), err)
			}
		})
	}
}
