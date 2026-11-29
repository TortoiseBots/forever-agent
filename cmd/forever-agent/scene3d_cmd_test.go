package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A command line that cannot name a map or a client is a usage error before anything is opened.
func TestScene3DUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"nothing":    {},
		"no install": {"scene3d-export", "--db2", "/x", "--map", "1", "--tiles", "0:0"},
		"no db2":     {"scene3d-export", "--install", "/x", "--map", "1", "--tiles", "0:0"},
		"no map":     {"scene3d-export", "--install", "/x", "--db2", "/y", "--tiles", "0:0"},
		"both":       {"scene3d-export", "--install", "/x", "--db2", "/y", "--map", "1", "--tiles", "0:0", "--around", "0,0"},
		"bad part":   {"scene3d-export", "--install", "/x", "--db2", "/y", "--map", "1", "--tiles", "0:0", "--with", "terrain,lol"},
		"bad tiles":  {"scene3d-export", "--install", "/x", "--db2", "/y", "--map", "1", "--tiles", "0"},
		"bad around": {"scene3d-export", "--install", "/x", "--db2", "/y", "--map", "1", "--around", "0"},
		"extra arg":  {"scene3d-export", "--install", "/x", "--db2", "/y", "--map", "1", "stray"},
	} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, &out, &errOut); code != exitUsage {
			t.Fatalf("%s: exit %d, want %d (stderr %q)", name, code, exitUsage, errOut.String())
		}
		if !strings.Contains(errOut.String(), "scene3d-export") {
			t.Fatalf("%s: no usage line: %q", name, errOut.String())
		}
	}
}

// A valid line with no install behind it fails at the client instead of writing an empty folder.
func TestScene3DMissingInstall(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"scene3d-export", "--install", filepath.Join(t.TempDir(), "nope"),
		"--db2", t.TempDir(), "--map", "1", "--tiles", "0:0", "--with", "terrain", "--out", t.TempDir()}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), ".build.info") {
		t.Fatalf("stderr does not name the client: %q", errOut.String())
	}
}

// The tile, position and icon readers accept the documented forms and nothing else.
func TestScene3DParsers(t *testing.T) {
	if ids, all, err := parseIcons("26093, 26094,26093"); err != nil || all || len(ids) != 2 || ids[0] != 26093 || ids[1] != 26094 {
		t.Fatalf("parseIcons = %v, %v, %v", ids, all, err)
	}
	if ids, all, err := parseIcons("all-cast"); err != nil || !all || ids != nil {
		t.Fatalf("parseIcons(all-cast) = %v, %v, %v", ids, all, err)
	}
	if ids, all, err := parseIcons(""); err != nil || all || len(ids) != 0 {
		t.Fatalf("parseIcons(empty) = %v, %v, %v", ids, all, err)
	}
	for _, bad := range []string{"0", "x", ",", "-1", "all"} {
		if _, _, err := parseIcons(bad); err == nil {
			t.Fatalf("parseIcons(%q) accepted", bad)
		}
	}
	ts, err := parseTiles("29:40, 30:41")
	if err != nil || len(ts) != 2 || ts[0].Row != 29 || ts[0].Col != 40 || ts[1].Row != 30 || ts[1].Col != 41 {
		t.Fatalf("parseTiles = %v, %v", ts, err)
	}
	for _, bad := range []string{"", "1", "1:2:3", "a:2", "1:b"} {
		if _, err := parseTiles(bad); err == nil {
			t.Fatalf("parseTiles(%q) accepted", bad)
		}
	}
	if x, y, err := parseXY("-1600.5, 4400"); err != nil || x != -1600.5 || y != 4400 {
		t.Fatalf("parseXY = %v, %v, %v", x, y, err)
	}
	for _, bad := range []string{"", "1", "1,", "a,2"} {
		if _, _, err := parseXY(bad); err == nil {
			t.Fatalf("parseXY(%q) accepted", bad)
		}
	}
}
