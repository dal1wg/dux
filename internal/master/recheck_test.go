package master

import (
	"strings"
	"testing"
)

func TestRecheckRequestRequiresOneIntegerVersion(t *testing.T) {
	for _, raw := range []string{
		``, `null`, `{}`, `{"version":null}`, `{"version":0}`, `{"version":-1}`,
		`{"version":1.0}`, `{"version":"1"}`, `{"version":9223372036854775808}`,
		`{"Version":1}`, `{"version":1,"version":2}`, `{"version":1,"other":2}`,
		`{"version":1} {"version":2}`,
	} {
		var req recheckRequest
		if err := decodeJSONBody(strings.NewReader(raw), &req); err == nil {
			t.Errorf("accepted malformed recheck request %q", raw)
		}
	}
	var req recheckRequest
	if err := decodeJSONBody(strings.NewReader(`{"version":42}`), &req); err != nil || req.Version != 42 {
		t.Fatalf("valid recheck request: %+v, %v", req, err)
	}
}
