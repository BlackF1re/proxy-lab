package check

import (
	"testing"
)

func TestLabControlValidationAndNames(t *testing.T) {
	data := []byte(`{"sources":["https://example.com/a","https://example.com/a"],"input_mode":"subscriptions","alive_workers":32,"fetch_workers":6,"content_workers":16,"speed_workers":2}`)
	c, e := ParseLabControl(data)
	if e != nil || c.Sources == nil || len(*c.Sources) != 1 {
		t.Fatalf("%v %v", c, e)
	}
	if _, e := ParseLabControl([]byte(`{"sources":["https://127.0.0.1/a"]}`)); e == nil {
		t.Fatal("private URL accepted")
	}
	if _, e := ParseLabControl([]byte(`{"speed_workers":100}`)); e == nil {
		t.Fatal("worker limit ignored")
	}
	if validNameTemplate("{unknown}") {
		t.Fatal("unknown token accepted")
	}
	r := Result{Country: "DE", Proxy: map[string]any{"type": "vless"}}
	counts := map[string]int{}
	used := map[string]bool{}
	a := renderLabName("{country}", r, "id", 20, counts, used)
	b := renderLabName("{country}", r, "id", 20, counts, used)
	if a != "DE" || b != "DE_2" {
		t.Fatalf("%q %q", a, b)
	}
}

func TestLabNamesUseObservedExitAndProtocol(t *testing.T) {
	id := "0123456789abcdef"
	result := Result{
		Country: "US",
		IP: "8.8.8.8",
		Proxy: map[string]any{"type": "vless", "tls": true, "reality-opts": map[string]any{"public-key": "test-key"}},
	}
	if !validNameTemplate(defaultLabNameTemplate) {
		t.Fatal("default name template is invalid")
	}
	counts, used := map[string]int{}, map[string]bool{}
	if got := renderLabName(legacyLabNameTemplate, result, id, 0, counts, used); got != "🇺🇸USA | 8.8.8.8 | vless+reality" {
		t.Errorf("known exit: %q", got)
	}
	if got := renderLabName(defaultLabNameTemplate, result, "abcdef0123456789", 0, counts, used); got != "🇺🇸USA | 8.8.8.8 #abcdef012345 | vless+reality" {
		t.Errorf("shared exit: %q", got)
	}
	result = Result{Country: "XX", Proxy: map[string]any{"type": "socks5", "server": "incoming.example"}}
	if got := renderLabName(defaultLabNameTemplate, result, id, 0, counts, used); got != "🌐Unknown | 0123456789ab | socks5" {
		t.Errorf("unknown exit: %q", got)
	}
}

func TestHTTPSourceOptIn(t *testing.T){
 for _,x:=range []struct{json string;ok bool}{
 {`{"sources":["http://example.com:2054/sub/test"]}`,false},
 {`{"allow_http_sources":true,"sources":["http://example.com:2054/sub/test","https://example.net/sub"]}`,true},
 {`{"allow_http_sources":true,"sources":["http://127.0.0.1/sub"]}`,false},
 {`{"allow_http_sources":true,"sources":["http://user:password@example.com/sub"]}`,false},
 {`{"allow_http_sources":true,"sources":["ftp://example.com/sub"]}`,false},
 {`{"allow_http_sources":true,"publish_url":"http://example.com/aggregate/upload/"}`,false},
 }{_,e:=ParseLabControl([]byte(x.json));if (e==nil)!=x.ok{t.Fatalf("%s: %v",x.json,e)}}
}
