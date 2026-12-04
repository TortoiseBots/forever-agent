package world

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command"
)

// The gm and bot methods take the caller's reply timing: quiet_ms ends a tokenless reply after that long without a
// new line, wait_ms is the line's deadline. A script that knows its reply is one short line no longer pays the 1.5 s
// default quiet window on every line.

// TestServeGMQuietMSEndsTheReplyEarly: a line the server answers with one line returns after quiet_ms, not after the
// default 1.5 s.
func TestServeGMQuietMSEndsTheReplyEarly(t *testing.T) {
	f := newFakeServer(t)
	f.serveGMSay = func(said string) (string, bool) { return "X: 1 Y: 2 Z: 3", strings.HasPrefix(said, ".gps") }
	defer f.close()
	a := startGM(t, f)
	a.mustCall(t, "gm", map[string]any{"text": ".gps"}) // the first line also confirms the GM guard
	start := time.Now()
	var out ServeCommand
	json.Unmarshal(a.mustCall(t, "gm", map[string]any{"text": ".gps", "quiet_ms": 150}), &out)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("quiet_ms 150 took %v", d)
	}
	if len(out.Lines) != 1 || out.Lines[0] != "X: 1 Y: 2 Z: 3" {
		t.Fatalf("the reply is %+v", out)
	}
	start = time.Now()
	a.mustCall(t, "gm", map[string]any{"text": ".gps"})
	if d := time.Since(start); d < 1400*time.Millisecond {
		t.Fatalf("without quiet_ms the reply ended after %v, before the default quiet window", d)
	}
	a.stop(t)
	f.wait(t)
}

// TestServeGMWaitMSDoesNotShortenASilentLine: a line that prints nothing when it works lasts its silence wait, the
// window a refusal has to arrive in; a shorter wait_ms does not shorten it, and a longer one lengthens it.
func TestServeGMWaitMSDoesNotShortenASilentLine(t *testing.T) {
	old := silentLineWait
	silentLineWait = 700 * time.Millisecond
	defer func() { silentLineWait = old }()
	f := newFakeServer(t)
	f.serveGMScript = func(said string) (bool, *[3]float32) { return strings.HasPrefix(said, ".respawn"), nil }
	defer f.close()
	a := startGM(t, f)
	a.mustCall(t, "gm", map[string]any{"text": ".respawn"})
	for _, c := range []struct {
		waitMS int
		least  time.Duration
	}{{100, 650 * time.Millisecond}, {1200, 1150 * time.Millisecond}} {
		start := time.Now()
		var out ServeCommand
		json.Unmarshal(a.mustCall(t, "gm", map[string]any{"text": ".respawn", "wait_ms": c.waitMS}), &out)
		if d := time.Since(start); d < c.least {
			t.Fatalf("wait_ms %d on a silent line ended after %v, want at least %v", c.waitMS, d, c.least)
		}
		if !out.Complete || len(out.Lines) != 0 {
			t.Fatalf("the silent line answered %+v", out)
		}
	}
	a.stop(t)
	f.wait(t)
}

// TestServeGMShortWaitKeepsADelayedRefusal: a silent line's refusal that arrives after the caller's wait_ms (but
// inside the line's own refusal window) is still the refusal, never a success with no lines.
func TestServeGMShortWaitKeepsADelayedRefusal(t *testing.T) {
	old := silentLineWait
	silentLineWait = 900 * time.Millisecond
	defer func() { silentLineWait = old }()
	f := newFakeServer(t)
	f.serveGMSay = func(said string) (string, bool) {
		if !strings.HasPrefix(said, ".respawn") {
			return "", false
		}
		time.Sleep(300 * time.Millisecond) // a loaded core: the refusal comes after the caller's 50 ms
		return "You must select a creature.", true
	}
	defer f.close()
	a := startGM(t, f)
	a.mustFail(t, "gm", map[string]any{"text": ".respawn", "wait_ms": 50, "quiet_ms": 50}, -32003, "You must select a creature")
	a.stop(t)
	f.wait(t)
}

// TestServeGMQuietKeepsTheRefusal: a shorter quiet window does not turn a silent line's refusal into a success.
func TestServeGMQuietKeepsTheRefusal(t *testing.T) {
	f := newFakeServer(t)
	f.serveGMSay = func(said string) (string, bool) {
		return "You must select a creature.", strings.HasPrefix(said, ".respawn")
	}
	defer f.close()
	a := startGM(t, f)
	a.mustFail(t, "gm", map[string]any{"text": ".respawn", "quiet_ms": 100, "wait_ms": 1000}, -32003, "You must select a creature")
	a.stop(t)
	f.wait(t)
}

// TestServeReplyTimingBounds: negative values and values over 30 s are refused before any line goes out.
func TestServeReplyTimingBounds(t *testing.T) {
	f := newFakeServer(t)
	f.serveGMSay = func(said string) (string, bool) { return "ok", true }
	defer f.close()
	a := startGM(t, f)
	for _, c := range []struct {
		method string
		params map[string]any
		want   string
	}{
		{"gm", map[string]any{"text": ".gps", "quiet_ms": -1}, "must not be negative"},
		{"gm", map[string]any{"text": ".gps", "wait_ms": -1}, "must not be negative"},
		{"gm", map[string]any{"text": ".gps", "quiet_ms": 30001}, "quiet window is at most 30s"},
		{"gm", map[string]any{"text": ".gps", "wait_ms": 30001}, "deadline is at most 30s"},
		{"bot", map[string]any{"line": ".tb state", "quiet_ms": 30001}, "quiet window is at most 30s"},
		{"bot", map[string]any{"line": ".tb state", "quiet_ms": -5}, "must not be negative"},
	} {
		a.mustFail(t, c.method, c.params, -32003, c.want)
	}
	a.stop(t)
	f.wait(t)
}

// TestServeBotQuietMSEndsTheReplyEarly: an owner's `.bot` line with quiet_ms ends after that window.
func TestServeBotQuietMSEndsTheReplyEarly(t *testing.T) {
	f := newFakeServer(t)
	f.serveMode = true
	defer f.close()
	f.serveGMSay = func(said string) (string, bool) { return "OWNER-WHO-ANSWER", said == ".bot who" }
	steps := &stepLog{}
	a := startServeDaemon(t, f, steps)
	start := time.Now()
	var bot ServeCommand
	json.Unmarshal(a.mustCall(t, "bot", map[string]any{"line": ".bot who", "quiet_ms": 150}), &bot)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("quiet_ms 150 took %v\n%s", d, steps.joined())
	}
	if !strings.Contains(strings.Join(bot.Lines, "|"), "OWNER-WHO-ANSWER") {
		t.Fatalf("bot answered %+v\n%s", bot, steps.joined())
	}
	a.stop(t)
	f.wait(t)
}

// TestReplyTimingDrainsAShortWait: wait_ms alone (no quiet_ms) can end a reply at its deadline with a line still on
// the way, so it arms the drain exactly as a short quiet_ms does; a wait at the default window or above changes
// nothing.
func TestReplyTimingDrainsAShortWait(t *testing.T) {
	for _, c := range []struct {
		quietMS, waitMS int
		want            time.Duration
	}{
		{0, 50, command.DefaultQuiet},
		{0, 0, 0},
		{0, 1500, 0},
		{100, 0, command.DefaultQuiet},
		{1500, 0, 0},
	} {
		opts, err := replyTiming(c.quietMS, c.waitMS, command.DefaultQuiet)
		if err != nil {
			t.Fatalf("quiet %d wait %d: %v", c.quietMS, c.waitMS, err)
		}
		if opts.TailQuiet != c.want {
			t.Fatalf("quiet %d wait %d: TailQuiet %v, want %v", c.quietMS, c.waitMS, opts.TailQuiet, c.want)
		}
	}
}
