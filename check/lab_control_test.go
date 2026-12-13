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
