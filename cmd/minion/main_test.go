package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMinionRejectsPlatformDatabaseCredentials(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "minion.json")
	content := `{"host_id":"10000000-0000-4000-8000-000000000001","gateway_addr":"127.0.0.1:7443","database":{"dsn":"secret"}}`
	if err := os.WriteFile(cfg, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"run", "--config=" + cfg}, &out, &errOut); code != 1 {
		t.Fatalf("minion run exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "unknown field") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}

func TestMinionHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"help"}, &out, &errOut); code != 0 {
		t.Fatalf("help code = %d", code)
	}
	if !strings.Contains(out.String(), "never receives platform database") {
		t.Fatalf("minion help missing security note: %s", out.String())
	}
}
