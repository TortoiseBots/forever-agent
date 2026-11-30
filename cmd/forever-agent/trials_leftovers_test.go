package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTrialsLeftoversCommand proves the subcommand is dispatched and prints the
// bench records of the named character in the documented row form, read-only.
func TestTrialsLeftoversCommand(t *testing.T) {
	dir := t.TempDir()
	raw := `[{"server":"srv","character":"Bnpri","item":7720,"guid":"12345","units":1,"baseline":0,"trial":"priest-holy-heal-latency","run":"r1"}]`
	if err := os.WriteFile(filepath.Join(dir, "character-grants-srv-Bnpri.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := trialsCmd(context.Background(), []string{"leftovers", "--server", "srv", "--state-dir", dir, "bnpri"}, &out, &errb)
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s", code, errb.String())
	}
	got := out.String()
	if !strings.Contains(got, "leftover character=bnpri source=journal item=7720 guid=12345 units=1 baseline=0 trial=priest-holy-heal-latency run=r1") {
		t.Fatalf("output %q", got)
	}
	if !strings.Contains(got, "leftovers: 1 character(s), 1 row(s)") {
		t.Fatalf("summary missing from %q", got)
	}
}

// TestTrialsLeftoversCommandNeedsAServer proves the required flag is enforced
// before any file is read.
func TestTrialsLeftoversCommandNeedsAServer(t *testing.T) {
	var out, errb bytes.Buffer
	if code := trialsCmd(context.Background(), []string{"leftovers", "someone"}, &out, &errb); code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(errb.String(), "--server is required") {
		t.Fatalf("stderr %q", errb.String())
	}
}
