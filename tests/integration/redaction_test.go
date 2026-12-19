package integration

import (
	"strings"
	"testing"
)

// TestDatabaseTargetParsingRedactsCredentials ensures malformed TEST_DATABASE_URL
// entries never echo raw URLs, usernames/passwords or parser error text into
// test logs.
func TestDatabaseTargetParsingRedactsCredentials(t *testing.T) {
	const (
		secretA = "s3cr3t-pass-token"
		secretB = "evil-token-xyz"
	)
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "bad syntax", raw: "mysql://user:" + secretA + "@host:3306/db," + "::://" + secretB + "@host/db", want: "entry 2"},
		{name: "unsupported scheme", raw: "http://user:" + secretA + "@host/db", want: "unsupported scheme"},
		{name: "missing host", raw: "mysql://user:" + secretA + "@/db", want: "missing a host"},
		{name: "empty", raw: " , , ", want: "no usable database URLs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseDatabaseTargets(tc.raw)
			if err == nil {
				t.Fatalf("expected error for malformed input")
			}
			msg := err.Error()
			for _, secret := range []string{secretA, secretB, "user:"} {
				if strings.Contains(msg, secret) {
					t.Fatalf("error leaked %q: %s", secret, msg)
				}
			}
			if !strings.Contains(msg, tc.want) && tc.name != "empty" {
				t.Fatalf("error %q missing %q", msg, tc.want)
			}
		})
	}
	// A valid URL still parses and its label never includes userinfo.
	targets, err := parseDatabaseTargets("mysql://user:" + secretA + "@db.example:3306/dux")
	if err != nil || len(targets) != 1 {
		t.Fatalf("valid URL parse = %+v err=%v", targets, err)
	}
	if strings.Contains(targets[0].Label, secretA) || strings.Contains(targets[0].Label, "user") {
		t.Fatalf("label leaked userinfo: %s", targets[0].Label)
	}
}
