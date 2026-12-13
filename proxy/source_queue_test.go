package proxies

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestSourceQueueKeepsWorkingWhileFirstURLWaits(t *testing.T) {
	firstStarted := make(chan struct{})
	thirdStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/first":
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-r.Context().Done():
				return
			}
		case "/third":
			close(thirdStarted)
		}
		fmt.Fprintf(w, "proxies: [{name: %s, type: socks5}]\n", r.URL.Path[1:])
	}))
	defer server.Close()
	original := *config.GlobalConfig
	defer func() { *config.GlobalConfig = original }()
	config.GlobalConfig.DNS.Enable = false
	config.GlobalConfig.NodeType = nil

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = WithLabSources(ctx, []string{server.URL + "/first", server.URL + "/second", server.URL + "/third"}, 2)
	var names []string
	done := make(chan error, 1)
	go func() {
		done <- GetProxies(ctx, func(nodes []map[string]any) error {
			names = append(names, nodes[0]["name"].(string))
			return nil
		})
	}()
	select {
	case <-firstStarted:
	case <-ctx.Done():
	}
	select {
	case <-thirdStarted:
		close(releaseFirst)
	case <-ctx.Done():
		cancel()
		<-done
		t.Fatal("third URL was blocked by the first URL")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if want := []string{"first", "second", "third"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("consumed %v, want %v", names, want)
	}
}

func TestSourceQueueReusesConnectionAcrossURLs(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "proxies: [{name: %s, type: socks5}]\n", r.URL.Path[1:])
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	original := *config.GlobalConfig
	defer func() { *config.GlobalConfig = original }()
	config.GlobalConfig.DNS.Enable = false
	config.GlobalConfig.NodeType = nil

	ctx := WithLabSources(context.Background(), []string{server.URL + "/first", server.URL + "/second"}, 1)
	if err := GetProxies(ctx, func([]map[string]any) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("opened %d connections for two URLs, want 1", got)
	}
}
