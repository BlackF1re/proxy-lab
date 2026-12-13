package save

import (
	"reflect"
	"testing"

	"github.com/BlackF1re/proxy-lab/check"
)

func TestPreferredRequiresObservedExitIP(t *testing.T) {
	results := []check.Result{
		{Proxy: map[string]any{"name": "Belgium"}, Country: "DE", IP: "1.1.1.1"},
		{Proxy: map[string]any{"name": "Germany"}, Country: "BE", IP: "8.8.8.8"},
		{Country: "EE", IP: "192.168.1.1"},
		{Country: "LT"},
		{Country: "SE", IP: "2606:4700:4700::1111"},
	}
	if got := preferredIndices(results); !reflect.DeepEqual(got, []int{1, 4}) {
		t.Fatalf("preferred indices = %v, want [1 4]", got)
	}
}
