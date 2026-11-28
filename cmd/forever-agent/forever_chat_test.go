package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestPartyCheckReadyWaitRequiresReadyCheck(t *testing.T) {
	t.Setenv("FOREVER_PASSWORD", "x")
	base := []string{"party-check", "--rest", "127.0.0.1:1", "--rpc", "127.0.0.1:2", "--ca", "ca.pem", "--account", "a@b", "--character", "XXXXXX"}
	for _, args := range [][]string{
		append(append([]string{}, base...), "--ready-wait", "40s"),
		append(append([]string{}, base...), "--ready-wait", "10s"),
	} {
		var stdout, stderr bytes.Buffer
		code := foreverCmd(context.Background(), args, &stdout, &stderr)
		if code != exitUsage || !strings.Contains(stderr.String(), "--ready-wait needs --ready-check") {
			t.Fatalf("%v: code=%d stderr=%q, want exitUsage with --ready-wait needs --ready-check", args, code, stderr.String())
		}
	}
}
