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

// TestTrialsLeftoversCommandReportsAnIncompleteListing proves a character whose journals cannot be listed is
// reported as INCOMPLETE on stdout and stderr, prints no normal summary, and exits non-zero, so no one cleans from
// a partial listing.
func TestTrialsLeftoversCommandReportsAnIncompleteListing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "character-grants-srv-Bnpri.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := trialsCmd(context.Background(), []string{"leftovers", "--server", "srv", "--state-dir", dir, "bnpri"}, &out, &errb)
	if code == exitOK {
		t.Fatalf("exit %d, want non-zero", code)
	}
	got := out.String()
	if !strings.Contains(got, "INCOMPLETE: do not clean up from this listing") {
		t.Fatalf("stdout %q, want the top-level INCOMPLETE header", got)
	}
	if !strings.Contains(got, "leftovers: INCOMPLETE: bnpri:") {
		t.Fatalf("stdout %q, want the failed character's INCOMPLETE status line", got)
	}
	if strings.Contains(got, "leftovers: 0 character(s), 0 row(s)") {
		t.Fatalf("stdout %q, want no normal summary from an incomplete listing", got)
	}
	if !strings.Contains(errb.String(), "INCOMPLETE") {
		t.Fatalf("stderr %q, want the INCOMPLETE marker", errb.String())
	}
}

// TestTrialsLeftoversCommandMarksAMixedRequestIncomplete proves a request in which one character lists and another
// cannot still reads as incomplete on stdout: the good character's rows stay, the header and the failed
// character's status are printed, and no normal summary can be mistaken for a complete listing.
func TestTrialsLeftoversCommandMarksAMixedRequestIncomplete(t *testing.T) {
	dir := t.TempDir()
	good := `[{"server":"srv","character":"Bnpri","item":7720,"guid":"12345","units":1,"baseline":0,"trial":"priest-holy-heal-latency","run":"r1"}]`
	if err := os.WriteFile(filepath.Join(dir, "character-grants-srv-Bnpri.json"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "character-grants-srv-Bnmag.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := trialsCmd(context.Background(), []string{"leftovers", "--server", "srv", "--state-dir", dir,
		"bnpri", "bnmag"}, &out, &errb)
	if code == exitOK {
		t.Fatalf("exit %d, want non-zero", code)
	}
	got := out.String()
	if !strings.Contains(got, "INCOMPLETE: do not clean up from this listing") {
		t.Fatalf("stdout %q, want the top-level INCOMPLETE header", got)
	}
	if !strings.Contains(got, "leftovers: INCOMPLETE: bnmag:") {
		t.Fatalf("stdout %q, want the failed character's INCOMPLETE status line", got)
	}
	if !strings.Contains(got, "leftover character=bnpri source=journal item=7720") {
		t.Fatalf("stdout %q, want the listed character's row", got)
	}
	if strings.Contains(got, "character(s), ") {
		t.Fatalf("stdout %q, want no normal summary from an incomplete listing", got)
	}
	if strings.Contains(got, "character=bnmag") {
		t.Fatalf("stdout %q, want no rows for the failed character", got)
	}
}

// TestTrialsLeftoversCommandRefusesAServeOfAnotherServer proves the live reads are never attached to a serve whose
// slot.json names another server than the records' --server: a same-name character on another realm would mark
// this realm's instances from the wrong world.
func TestTrialsLeftoversCommandRefusesAServeOfAnotherServer(t *testing.T) {
	dir := rpcCLITestDir(t, 45678, rpcCLITestToken(t))
	var out, errb bytes.Buffer
	code := trialsCmd(context.Background(), []string{"leftovers", "--server", "other", "--state-dir", t.TempDir(),
		"--dir", dir, "Gbmage"}, &out, &errb)
	if code != exitUsage {
		t.Fatalf("exit %d, want %d (stderr %q)", code, exitUsage, errb.String())
	}
	if !strings.Contains(errb.String(), `serves server "test1"`) {
		t.Fatalf("stderr %q, want the daemon's server named", errb.String())
	}
}
