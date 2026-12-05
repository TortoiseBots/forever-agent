package command

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/chat"
	"github.com/pjerra/forever-agent/internal/forever/wire"
)

// scriptTransport is a Transport driven by a script and a fake clock: each fed line advances the clock, and the
// pump then advances it until the collector's own clock says it is done.
type scriptTransport struct {
	lines   []chat.Line
	step    time.Duration
	clock   *time.Time
	sent    []string
	sentAt  []time.Time
	sendErr error
	pumpErr error
}

func (t *scriptTransport) SendCommand(_ context.Context, line string) error {
	if t.sendErr != nil {
		return t.sendErr
	}
	t.sent = append(t.sent, line)
	t.sentAt = append(t.sentAt, *t.clock)
	return nil
}

func (t *scriptTransport) Pump(ctx context.Context, feed func(chat.Line), done func() bool) error {
	if t.pumpErr != nil {
		return t.pumpErr
	}
	for _, l := range t.lines {
		*t.clock = t.clock.Add(t.step)
		feed(l)
		if done() {
			return nil
		}
	}
	for range 100000 {
		*t.clock = t.clock.Add(t.step)
		if done() {
			return nil
		}
	}
	return nil
}

func newScript(lines []chat.Line) (*scriptTransport, time.Time, func() time.Time) {
	start := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	clock := start
	t := &scriptTransport{lines: lines, step: 100 * time.Millisecond, clock: &clock}
	return t, start, func() time.Time { return clock }
}

func sys(text string) chat.Line { return chat.Line{Type: chat.TypeSystem, Text: text} }
func say(name, text string) chat.Line {
	return chat.Line{Type: chat.TypeSay, SenderName: name, Text: text}
}

func TestReplyLineParsing(t *testing.T) {
	cases := []struct {
		raw   string
		kind  string
		field map[string]string
		token string
		words int
	}{
		{raw: "state bot=Tbtank hp=612 resting=no #t1", kind: "state", field: map[string]string{"bot": "Tbtank", "hp": "612", "resting": "no"}, token: "t1"},
		{raw: "state-end count=1 resting=0 target=Tbtank #t1", kind: "state-end", field: map[string]string{"count": "1", "resting": "0", "target": "Tbtank"}, token: "t1"},
		{raw: "error=no-such-player cmd=state #t9", kind: "error", field: map[string]string{"code": "no-such-player", "cmd": "state"}, token: "t9"},
		{raw: "Module: 4 bots online", kind: "Module:", words: 3},
		{raw: "order bot=Tbtank verb=pull seq=41 status=queued #t7", kind: "order", field: map[string]string{"bot": "Tbtank", "verb": "pull", "seq": "41", "status": "queued"}, token: "t7"},
		{raw: "Command '.tb x' does not exist", kind: "Command", words: 5},
	}
	for _, c := range cases {
		ln := ParseReplyLine(c.raw)
		if ln.Kind != c.kind {
			t.Errorf("%q: kind %q, want %q", c.raw, ln.Kind, c.kind)
		}
		if ln.Token != c.token {
			t.Errorf("%q: token %q, want %q", c.raw, ln.Token, c.token)
		}
		for k, want := range c.field {
			if got, ok := ln.Get(k); !ok || got != want {
				t.Errorf("%q: field %s=%q (present %v), want %q", c.raw, k, got, ok, want)
			}
		}
		if c.words > 0 && len(ln.Words) != c.words {
			t.Errorf("%q: %d free word(s), want %d (%v)", c.raw, len(ln.Words), c.words, ln.Words)
		}
	}
}

func TestVisibleStripsColourAndLinks(t *testing.T) {
	cases := map[string]string{
		"|cffff0000red|r":                  "red",
		"a||b":                             "a||b",
		"a|b":                              "a|b",
		"|Hplayer:Tbtank|h[Tbtank]|h says": "[Tbtank] says",
		"|cffffff00|Hplayer:X|h[X]|h":      "[X]",
		"plain":                            "plain",
		"|n":                               "",
		"|cnothex":                         "|cnothex",
		"|Hunterminated":                   "unterminated",
	}
	for in, want := range cases {
		if got := Visible(in); got != want {
			t.Errorf("Visible(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTokenCollector(t *testing.T) {
	lines := []chat.Line{
		sys("welcome SENTINEL-UNRELATED"),
		sys("state bot=Tbtank hp=612 #t1"),
		sys("someone else's state-end count=1 resting=0 #zzz"),
		sys("state bot=Tbdps1 hp=500 #t1"),
		sys("state-end count=2 resting=0 target=party:Tbtank #t1"),
	}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb state party", Options{Token: "t1", EndKind: "state-end", Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !rep.Complete || rep.End != "state-end" {
		t.Fatalf("reply: complete %v, end %q", rep.Complete, rep.End)
	}
	if len(rep.Raw) != 3 {
		t.Fatalf("%d collected line(s), want 3: %v", len(rep.Raw), rep.Raw)
	}
	if rep.Lines[0].Kind != "state" || rep.Lines[2].Kind != "state-end" {
		t.Fatalf("kinds: %v", rep.Lines)
	}
	if len(tr.sent) != 1 || tr.sent[0] != ".tb state party #t1" {
		t.Fatalf("sent %v", tr.sent)
	}
}

func TestTokenReplySplitOverMessages(t *testing.T) {
	// Each line arrives in its own read; the pump feeds them one at a time, as the session's packet loop does.
	lines := []chat.Line{
		sys("state bot=Tbtank hp=612 #t2"),
		sys("state bot=Tbdps1 hp=500 #t2"),
		sys("state-end count=2 resting=0 #t2"),
	}
	tr, _, now := newScript(lines)
	tr.step = 400 * time.Millisecond // a gap longer than the quiet window: a token reply ignores it
	rep, err := Run(context.Background(), tr, ".tb state", Options{Token: "t2", EndKind: "state-end", Quiet: 100 * time.Millisecond, Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Raw) != 3 || !rep.Complete {
		t.Fatalf("%d line(s), complete %v", len(rep.Raw), rep.Complete)
	}
}

func TestQuietWindowEndsTokenlessReply(t *testing.T) {
	lines := []chat.Line{
		sys("Module: enabled"),
		sys("Module: 4 bot session(s)"),
	}
	tr, _, now := newScript(lines)
	tr.step = 100 * time.Millisecond
	rep, err := Run(context.Background(), tr, ".tb status", Options{Quiet: 500 * time.Millisecond, Deadline: 5 * time.Second, Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.End != "quiet" || !rep.Complete || len(rep.Raw) != 2 {
		t.Fatalf("end %q, complete %v, %d line(s)", rep.End, rep.Complete, len(rep.Raw))
	}
}

func TestDeadlineEndsAnIncompleteTokenReply(t *testing.T) {
	lines := []chat.Line{sys("state bot=Tbtank hp=612 #t3")}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb state", Options{Token: "t3", EndKind: "state-end", Deadline: 1500 * time.Millisecond, Now: now})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err %v, want ErrIncomplete", err)
	}
	if rep == nil || len(rep.Raw) != 1 || rep.Complete {
		t.Fatalf("reply %+v", rep)
	}
}

func TestNoReply(t *testing.T) {
	tr, _, now := newScript(nil)
	rep, err := Run(context.Background(), tr, ".server info", Options{Deadline: 1 * time.Second, Now: now})
	if !errors.Is(err, ErrNoReply) {
		t.Fatalf("err %v, want ErrNoReply", err)
	}
	if rep == nil || len(rep.Raw) != 0 {
		t.Fatalf("reply %+v", rep)
	}
}

// TestAllowEmptyQuietSuccess: a silent-success core command (HandleDebugBoundaryCommand, HandleNpcEvadeCommand:
// PSendSysMessage runs only for the failure ids) ends its quiet window with no line. With AllowEmpty that is
// a complete answer; without it, and on a deadline end, a tokened run, a refusal or an echo, it stays ErrNoReply.
func TestAllowEmptyQuietSuccess(t *testing.T) {
	tr, _, now := newScript(nil)
	rep, err := Run(context.Background(), tr, ".debug boundary", Options{Quiet: 500 * time.Millisecond, Deadline: 5 * time.Second, Now: now, AllowEmpty: true})
	if err != nil {
		t.Fatalf("AllowEmpty quiet: %v", err)
	}
	if !rep.Complete || rep.End != "quiet" || len(rep.Raw) != 0 {
		t.Fatalf("reply %+v", rep)
	}

	// Without the flag the same silence is no answer.
	tr, _, now = newScript(nil)
	if _, err := Run(context.Background(), tr, ".debug boundary", Options{Quiet: 500 * time.Millisecond, Deadline: 5 * time.Second, Now: now}); !errors.Is(err, ErrNoReply) {
		t.Fatalf("no-flag silence: err %v, want ErrNoReply", err)
	}
	// A deadline end with no line is no answer even with the flag.
	tr, _, now = newScript(nil)
	if _, err := Run(context.Background(), tr, ".debug boundary", Options{Quiet: 30 * time.Second, Deadline: time.Second, Now: now, AllowEmpty: true}); !errors.Is(err, ErrNoReply) {
		t.Fatalf("deadline silence: err %v, want ErrNoReply", err)
	}
	// Refusals and echoes still fail: quiet success never masks them.
	tr, _, now = newScript([]chat.Line{sys("Incorrect syntax.")})
	if _, err := Run(context.Background(), tr, ".debug boundary", Options{Quiet: 100 * time.Millisecond, Deadline: 5 * time.Second, Now: now, AllowEmpty: true}); !errors.Is(err, ErrSyntax) {
		t.Fatalf("refusal: err %v, want ErrSyntax", err)
	}
	tr, _, now = newScript([]chat.Line{say("Tbtank", ".debug boundary")})
	if _, err := Run(context.Background(), tr, ".debug boundary", Options{SelfName: "tbtank", Quiet: 100 * time.Millisecond, Deadline: 5 * time.Second, Now: now, AllowEmpty: true}); !errors.Is(err, ErrNoPermission) {
		t.Fatalf("echo: err %v, want ErrNoPermission", err)
	}
}

func TestSayEchoIsNoPermission(t *testing.T) {
	lines := []chat.Line{say("Tbtank", ".server info")}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".server info", Options{SelfName: "tbtank", Deadline: 2 * time.Second, Now: now})
	if !errors.Is(err, ErrNoPermission) {
		t.Fatalf("err %v, want ErrNoPermission", err)
	}
	if rep == nil || !rep.Echoed {
		t.Fatalf("reply %+v", rep)
	}
}

func TestRefusalTexts(t *testing.T) {
	cases := []struct {
		text string
		want error
	}{
		{"Command 'server info' does not exist", ErrUnknownCommand},
		{"Incorrect syntax.", ErrSyntax},
		{"Subcommand 'server nope' does not exist.", ErrSyntax},
		{"Command 'se' is ambiguous:", ErrSyntax},
		{"Possible subcommands:", ErrSyntax},
		{"Commands available to you:", ErrSyntax},
		{"Value 'abc' is not valid for type number.", ErrSyntax},
		{"Syntax: .server info", ErrSyntax},
	}
	for _, c := range cases {
		tr, _, now := newScript([]chat.Line{sys(c.text)})
		_, err := Run(context.Background(), tr, ".server info", Options{Deadline: 2 * time.Second, Now: now})
		if !errors.Is(err, c.want) {
			t.Errorf("%q: err %v, want %v", c.text, err, c.want)
		}
	}
}

func TestCollectorBounds(t *testing.T) {
	// The line cap: a token reply that never ends is stopped at MaxLines, not collected without bound.
	lines := make([]chat.Line, 0, MaxCollectedLines+10)
	for i := range MaxCollectedLines + 10 {
		lines = append(lines, sys("state bot=Tbtank i="+itoa(i)+" #t4"))
	}
	tr, _, now := newScript(lines)
	_, err := Run(context.Background(), tr, ".tb state", Options{Token: "t4", EndKind: "state-end", MaxLines: 8, Now: now})
	if !errors.Is(err, ErrReplyTooLong) {
		t.Fatalf("line cap: err %v, want ErrReplyTooLong", err)
	}
	// One line over the chat packet's text field.
	big := sys("state bot=Tbtank pad=" + strings.Repeat("x", MaxLineBytes) + " #t5")
	tr, _, now = newScript([]chat.Line{big})
	_, err = Run(context.Background(), tr, ".tb state", Options{Token: "t5", EndKind: "state-end", Now: now})
	if !errors.Is(err, ErrReplyTooLong) {
		t.Fatalf("line bound: err %v, want ErrReplyTooLong", err)
	}
	// The byte cap: many long lines and no end marker; past 64 KiB the run stops instead of growing.
	var many []chat.Line
	for range 20 {
		many = append(many, sys("state bot=Tbtank pad="+strings.Repeat("y", 4000)+" #t6"))
	}
	tr, _, now = newScript(many)
	_, err = Run(context.Background(), tr, ".tb state", Options{Token: "t6", EndKind: "state-end", Now: now})
	if !errors.Is(err, ErrReplyTooLong) {
		t.Fatalf("byte bound: err %v, want ErrReplyTooLong", err)
	}
}

func itoa(i int) string {
	const digits = "0123456789"
	if i == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = digits[i%10]
		i /= 10
	}
	return string(b[p:])
}

// concurrentTransport fails if two pumps overlap: the queue must serialise whole runs.
type concurrentTransport struct {
	inside atomic.Int32
	peak   atomic.Int32
}

func (c *concurrentTransport) SendCommand(context.Context, string) error { return nil }

func (c *concurrentTransport) Pump(ctx context.Context, feed func(chat.Line), done func() bool) error {
	n := c.inside.Add(1)
	for {
		peak := c.peak.Load()
		if n <= peak || c.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	c.inside.Add(-1)
	return nil
}

// TestSessionExclusiveRunHoldsTheChannel: no queued run starts while ExclusiveRun holds the channel — that is what
// keeps another command's reply out of a tokenless run's quiet window (the daemon's preflight read runs beside the
// queue and takes its lines from a tap) — while a caller on the goroutine the holder's queued calls need answers
// ErrBusy at once instead of waiting. Mutation: a blocking take in TryRun makes the daemon deadlock this test
// prevents (the preflight's next slice against the waiting method).
func TestSessionExclusiveRunHoldsTheChannel(t *testing.T) {
	tr := &enteredTransport{entered: make(chan struct{}, 2)}
	q := NewSession(tr)
	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := q.ExclusiveRun(context.Background(), Options{}, func() (*Reply, error) {
			close(inside)
			<-release
			return &Reply{End: "quiet", Raw: []string{"held"}}, nil
		})
		done <- err
	}()
	<-inside
	// An ordinary queued run waits its turn.
	ran := make(chan struct{})
	go func() {
		_, _ = q.Run(context.Background(), ".server info", Options{Deadline: 100 * time.Millisecond, Quiet: 10 * time.Millisecond})
		close(ran)
	}()
	select {
	case <-tr.entered:
		t.Fatal("a run started while the channel was exclusive")
	case <-time.After(20 * time.Millisecond):
	}
	// A run on the holder's own goroutine refuses at once.
	opts := Options{Deadline: 100 * time.Millisecond, Quiet: 10 * time.Millisecond}
	startedAt := time.Now()
	if _, err := q.TryRun(context.Background(), ".server info", opts); !errors.Is(err, ErrBusy) {
		t.Fatalf("TryRun while the channel was exclusive: %v, want ErrBusy", err)
	}
	if elapsed := time.Since(startedAt); elapsed > time.Second {
		t.Fatalf("TryRun waited %s on an exclusive channel", elapsed)
	}
	if len(tr.entered) != 0 {
		t.Fatal("TryRun sent a run while the channel was exclusive")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-ran
	if len(tr.entered) != 1 {
		t.Fatalf("the queued run did not start after the release")
	}
	if _, err := q.TryRun(context.Background(), ".server info", opts); errors.Is(err, ErrBusy) {
		t.Fatalf("TryRun on a free channel: %v", err)
	}
	select {
	case <-tr.entered:
	default:
		t.Fatal("TryRun did not run after the release")
	}
}

// TestSessionExclusiveRunKeepsTheTailRule: an exclusive run with its own transport is still one run on the channel:
// it waits out an earlier run's open quiet window before it sends, and its own reply opens the window a later run
// waits out. Mutation: an exclusive take that skips the rule lets an earlier run's late line enter the reply (a
// stray "Player not found!" refuses a preflight) and a cut-off reply's tail enter the next tokened run.
func TestSessionExclusiveRunKeepsTheTailRule(t *testing.T) {
	start := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	clock := start
	now := func() time.Time { return clock }
	tr := &scriptTransport{clock: &clock, step: 100 * time.Millisecond, lines: []chat.Line{sys("Module: line one")}}
	q := NewSession(tr)
	q.sleep = func(d time.Duration) { clock = clock.Add(d) }
	// A tokenless run ended at its line cap leaves its quiet window open.
	if _, err := q.Run(context.Background(), ".tb status", Options{Quiet: 500 * time.Millisecond, MaxLines: 1, Deadline: 5 * time.Second, Now: now}); err != nil {
		t.Fatalf("the tokenless run: %v", err)
	}
	tail := q.tailUntil
	if !tail.After(clock) {
		t.Fatalf("the tokenless run left no tail (until %s, now %s)", tail, clock)
	}
	// The exclusive run waits that window out before its own send.
	sentAt := time.Time{}
	rep, err := q.ExclusiveRun(context.Background(),
		Options{Quiet: 500 * time.Millisecond, Deadline: time.Second, Now: now},
		func() (*Reply, error) {
			sentAt = now()
			return &Reply{End: "deadline"}, nil // cut off: its own tail is still open
		})
	if err != nil || rep == nil {
		t.Fatalf("ExclusiveRun: %v %v", rep, err)
	}
	if sentAt.Before(tail) {
		t.Fatalf("the exclusive run sent at %s, inside the earlier tail (until %s)", sentAt, tail)
	}
	if want := sentAt.Add(500 * time.Millisecond); !q.tailUntil.Equal(want) {
		t.Fatalf("the exclusive run left its tail until %s, want %s", q.tailUntil, want)
	}
	// The next tokened run waits that window out before it sends.
	before := clock
	if _, err := q.Run(context.Background(), ".tb state #t9", Options{Token: "t9", EndKind: "state-end", Deadline: 200 * time.Millisecond, Now: now}); err == nil {
		t.Fatalf("the tokened run succeeded without an end line")
	}
	if got := tr.sentAt[len(tr.sentAt)-1].Sub(before); got < 500*time.Millisecond {
		t.Fatalf("the tokened run was sent %s after the exclusive one, want its 500ms quiet window", got)
	}
}

// enteredTransport signals the pump's start.
type enteredTransport struct{ entered chan struct{} }

func (t *enteredTransport) SendCommand(context.Context, string) error { return nil }

func (t *enteredTransport) Pump(context.Context, func(chat.Line), func() bool) error {
	t.entered <- struct{}{}
	return nil
}

func TestSessionSerialisesRuns(t *testing.T) {
	conn := &concurrentTransport{}
	q := NewSession(conn)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = q.Run(context.Background(), ".server info", Options{Deadline: 100 * time.Millisecond, Quiet: 10 * time.Millisecond})
		}()
	}
	wg.Wait()
	if peak := conn.peak.Load(); peak != 1 {
		t.Fatalf("%d pumps overlapped, want 1", peak)
	}
}

func TestTokens(t *testing.T) {
	for range 64 {
		tok, err := NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if !ValidToken(tok) {
			t.Fatalf("NewToken gave %q, which ValidToken refuses", tok)
		}
	}
	for _, bad := range []string{"", "with space", "tab\t", strings.Repeat("a", 33), "hash#"} {
		if ValidToken(bad) {
			t.Errorf("ValidToken(%q) = true", bad)
		}
	}
}

func TestRunValidatesTheLine(t *testing.T) {
	tr, _, now := newScript(nil)
	if _, err := Run(context.Background(), tr, "plain chat", Options{Now: now}); err == nil {
		t.Fatal("Run accepted a line that is not a command")
	}
	if len(tr.sent) != 0 {
		t.Fatalf("a refused line was sent: %v", tr.sent)
	}
}

func TestSayEchoByGUID(t *testing.T) {
	// The live server fills SenderName only for a whisper: a self say line carries the GUID and no name.
	self := wire.GUID{Low: 0x0801180000000007, High: 0}
	echo := chat.Line{Type: chat.TypeSay, SenderGUID: self, Text: ".gm on"}
	tr, _, now := newScript([]chat.Line{echo})
	rep, err := Run(context.Background(), tr, ".gm on", Options{SelfGUID: self, Deadline: 2 * time.Second, Now: now})
	if !errors.Is(err, ErrNoPermission) || rep == nil || !rep.Echoed {
		t.Fatalf("err %v, reply %+v", err, rep)
	}
	// Another player saying the same text is not a refusal.
	other := chat.Line{Type: chat.TypeSay, SenderGUID: wire.GUID{Low: 5}, Text: ".gm on"}
	tr, _, now = newScript([]chat.Line{other})
	if _, err := Run(context.Background(), tr, ".gm on", Options{SelfGUID: self, Quiet: 200 * time.Millisecond, Deadline: 1 * time.Second, Now: now}); !errors.Is(err, ErrNoReply) {
		t.Fatalf("another player's line: err %v, want ErrNoReply", err)
	}
}

func TestRefusalLineDoesNotCutATokenlessBlock(t *testing.T) {
	// The core's usage block for a command matched with wrong arguments: a middle line is a syntax refusal, but
	// the block is one answer and must all land in the same run.
	lines := []chat.Line{
		sys("### USAGE: .gm ..."),
		sys("Possible subcommands:"),
		sys("|- gm on"),
		sys("Syntax: .gm on"),
	}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".gm on extra", Options{Quiet: 200 * time.Millisecond, Deadline: 2 * time.Second, Now: now})
	if !errors.Is(err, ErrSyntax) {
		t.Fatalf("err %v, want ErrSyntax", err)
	}
	if len(rep.Raw) != 4 {
		t.Fatalf("%d line(s), want the whole block: %v", len(rep.Raw), rep.Raw)
	}
	if rep.End != "quiet" {
		t.Fatalf("end %q", rep.End)
	}
}

func TestSayEchoAfterAFirstLine(t *testing.T) {
	// A notification that is not an answer arrives first; the say echo is still the proof, and it is seen even
	// though a line was already collected.
	lines := []chat.Line{
		sys("You are muted for 5 seconds."),
		say("Tbtank", ".gm"),
	}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".gm", Options{SelfName: "Tbtank", Quiet: time.Second, Deadline: 3 * time.Second, Now: now})
	if !errors.Is(err, ErrNoPermission) {
		t.Fatalf("err %v, want ErrNoPermission", err)
	}
	if rep == nil || !rep.Echoed || rep.End != "echo" {
		t.Fatalf("reply %+v", rep)
	}
}

func TestSayEchoByGUIDAfterAFirstLine(t *testing.T) {
	// The live server fills no sender name for a say: the GUID finds the echo after a collected line.
	self := wire.GUID{Low: 0x0801180000000007}
	lines := []chat.Line{
		sys("Global notify: an announcement"),
		{Type: chat.TypeSay, SenderGUID: self, Text: ".gm"},
	}
	tr, _, now := newScript(lines)
	if _, err := Run(context.Background(), tr, ".gm", Options{SelfGUID: self, Quiet: time.Second, Deadline: 3 * time.Second, Now: now}); !errors.Is(err, ErrNoPermission) {
		t.Fatalf("err %v, want ErrNoPermission", err)
	}
}

func TestLateEchoOfAnEarlierCommand(t *testing.T) {
	// The echo is not this run's line but an earlier command's; a self say of any command text is the
	// fall-through, and this client never says one as chat.
	lines := []chat.Line{say("Tbtank", ".gm on")}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb state", Options{SelfName: "Tbtank", Deadline: 2 * time.Second, Now: now})
	if !errors.Is(err, ErrNoPermission) || rep == nil || !rep.Echoed {
		t.Fatalf("err %v, reply %+v", err, rep)
	}
}

func TestTokenedRefusalBeforeTheTokenIsAccepted(t *testing.T) {
	// Through Session, which owns the quiet rule: an untagged refusal before any tokened line is this run's.
	lines := []chat.Line{sys("Command 'tb state' does not exist")}
	tr, _, now := newScript(lines)
	q := NewSession(tr)
	_, err := q.Run(context.Background(), ".tb state #t1", Options{Token: "t1", EndKind: "state-end", Deadline: 2 * time.Second, Now: now})
	if !errors.Is(err, ErrUnknownCommand) {
		t.Fatalf("err %v, want ErrUnknownCommand", err)
	}
}

func TestTokenedRefusalAfterATokenedLineIsIgnored(t *testing.T) {
	// The tail of an earlier tokenless reply is unrelated traffic once this run has its own tokened line.
	lines := []chat.Line{
		sys("state bot=Tbtank hp=612 #t1"),
		sys("Syntax: .server info"),
		sys("state-end count=1 target=Tbtank #t1"),
	}
	tr, _, now := newScript(lines)
	q := NewSession(tr)
	rep, err := q.Run(context.Background(), ".tb state #t1", Options{Token: "t1", EndKind: "state-end", Deadline: 2 * time.Second, Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Refusal != nil || len(rep.Raw) != 2 || !rep.Complete {
		t.Fatalf("reply %+v", rep)
	}
}

func TestDirectRunRefusesUntaggedRefusalForAToken(t *testing.T) {
	// Run without a Session has no way to know that no other command's tail is pending, so an untagged refusal
	// is not this run's; the run ends incomplete instead.
	lines := []chat.Line{sys("Syntax: .server info")}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb state #t1", Options{Token: "t1", EndKind: "state-end", Deadline: 300 * time.Millisecond, Now: now})
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err %v, want ErrIncomplete", err)
	}
	if rep == nil || rep.Refusal != nil || len(rep.Raw) != 0 {
		t.Fatalf("reply %+v", rep)
	}
}

func TestSessionWaitsOutATokenlessTail(t *testing.T) {
	// A tokenless run ended by its line cap: its quiet window has not passed, so a tokened run must wait for it
	// before it is sent.
	start := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	clock := start
	now := func() time.Time { return clock }
	tr := &scriptTransport{clock: &clock, step: 100 * time.Millisecond, lines: []chat.Line{
		sys("Module: line one"),
		sys("Module: line two"),
	}}
	q := NewSession(tr)
	q.sleep = func(d time.Duration) { clock = clock.Add(d) }
	if _, err := q.Run(context.Background(), ".tb status", Options{Quiet: 500 * time.Millisecond, MaxLines: 2, Deadline: 5 * time.Second, Now: now}); err != nil {
		t.Fatalf("the tokenless run: %v", err)
	}
	if _, err := q.Run(context.Background(), ".tb state #t9", Options{Token: "t9", EndKind: "state-end", Deadline: 200 * time.Millisecond, Now: now}); err == nil {
		t.Fatalf("the tokened run succeeded without an end line")
	}
	if len(tr.sentAt) != 2 {
		t.Fatalf("sent %v", tr.sent)
	}
	if d := tr.sentAt[1].Sub(tr.sentAt[0]); d < 500*time.Millisecond {
		t.Fatalf("the tokened run was sent %s after the tokenless one, want at least its 500ms quiet window", d)
	}
}

func TestSessionCancelDuringTheTailWait(t *testing.T) {
	start := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	clock := start
	now := func() time.Time { return clock }
	tr := &scriptTransport{clock: &clock, step: 100 * time.Millisecond, lines: []chat.Line{sys("Module: line one")}}
	q := NewSession(tr)
	if _, err := q.Run(context.Background(), ".tb status", Options{Quiet: 500 * time.Millisecond, MaxLines: 1, Deadline: 5 * time.Second, Now: now}); err != nil {
		t.Fatalf("the tokenless run: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	q.sleep = func(time.Duration) { cancel() }
	if _, err := q.Run(ctx, ".tb state #t9", Options{Token: "t9", EndKind: "state-end", Deadline: time.Second, Now: now}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if len(tr.sent) != 1 {
		t.Fatalf("a cancelled run was sent: %v", tr.sent)
	}
}

func TestReplyLinesInPlayerChatAreNotCollected(t *testing.T) {
	// A reply-shaped line said, whispered or sent to the party by another player is not server text: it is not
	// collected and an end line among them does not end the run.
	lines := []chat.Line{
		{Type: chat.TypeSay, SenderName: "Other", Text: "state bot=X #t1"},
		{Type: chat.TypeWhisper, SenderName: "Other", Text: "state bot=X #t1"},
		{Type: chat.TypeParty, SenderName: "Other", Text: "state-end count=1 #t1"},
		sys("state bot=X #t1"),
		sys("state-end count=1 #t1"),
	}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb state", Options{Token: "t1", EndKind: "state-end", Deadline: 2 * time.Second, Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Raw) != 2 || rep.Lines[1].Kind != "state-end" || !rep.Complete {
		t.Fatalf("reply %+v", rep)
	}
}

func TestDuplicateKeysOnOneLine(t *testing.T) {
	ln := ParseReplyLine("state bot=A bot=B hp=1 #t1")
	if ln.Bad == "" {
		t.Fatalf("a duplicate key was accepted: %+v", ln)
	}
	if got, _ := ln.Get("bot"); got != "A" {
		t.Fatalf("the first value was not kept: %q", got)
	}
}

func FuzzParseReplyLine(f *testing.F) {
	for _, seed := range []string{
		"state bot=A hp=1 #t1", "error code=x cmd=y #t1", "state-end count=1 #t1",
		"Command 'x' does not exist", "state bot=A bot=B #t1", "", "#t1", "state =x", "a=b=c #t1",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		ln := ParseReplyLine(raw)
		if len(ln.Keys) != len(ln.Fields) {
			t.Fatalf("%q: %d key(s), %d field(s)", raw, len(ln.Keys), len(ln.Fields))
		}
		for _, k := range ln.Keys {
			if k == "" {
				t.Fatalf("%q: an empty key", raw)
			}
			if _, ok := ln.Fields[k]; !ok {
				t.Fatalf("%q: key %q has no field", raw, k)
			}
		}
		if ln.Token != "" && !ValidToken(ln.Token) {
			t.Fatalf("%q: token %q is invalid", raw, ln.Token)
		}
	})
}

func FuzzVisible(f *testing.F) {
	for _, seed := range []string{
		"plain", "|cffff0000red|r", "a||b", "|Hplayer:X|h[X]|h", "|Hunterminated", "|", "||", "|T1|t", "|n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := Visible(s)
		if len(out) > len(s) {
			t.Fatalf("Visible(%q) grew to %q", s, out)
		}
	})
}

// TestSilentWaitsForTheDeadline: a Silent command is a success only when nothing came in the whole deadline, so a
// refusal that arrives after the quiet window is still caught (the AllowEmpty run ended at the quiet window and
// missed it); a line ends the run as an answer; Confirm ends it early as confirmed.
func TestSilentWaitsForTheDeadline(t *testing.T) {
	tr, _, now := newScript(nil)
	rep, err := Run(context.Background(), tr, ".die", Options{Quiet: 500 * time.Millisecond, Deadline: 5 * time.Second, Now: now, Silent: true})
	if err != nil || !rep.Complete || rep.End != "deadline" || len(rep.Raw) != 0 {
		t.Fatalf("silent run: %v %+v", err, rep)
	}
	if rep.Elapsed < 5*time.Second {
		t.Fatalf("a silent run ended after %v, before its deadline", rep.Elapsed)
	}
	tr, _, now = newScript([]chat.Line{sys("You must select a character or a creature.")})
	rep, err = Run(context.Background(), tr, ".die", Options{Quiet: 100 * time.Millisecond, Deadline: 5 * time.Second, Now: now, Silent: true})
	if err != nil || len(rep.Raw) != 1 {
		t.Fatalf("a line of a silent command: %v %+v", err, rep)
	}
	tr, _, now = newScript(nil)
	rep, err = Run(context.Background(), tr, ".go xyz 1 2 3", Options{Quiet: 500 * time.Millisecond, Deadline: 5 * time.Second, Now: now, Silent: true,
		Confirm: func() bool { return true }})
	if err != nil || rep.End != "confirmed" || !rep.Complete {
		t.Fatalf("a confirmed run: %v %+v", err, rep)
	}
}

// TestAllowEmptyQuietEndKeepsTheTail: a run that ended quietly with no line proves nothing about a refusal still on
// its way, so the session keeps its tail window and the next tokened run does not take that refusal for its own.
func TestAllowEmptyQuietEndKeepsTheTail(t *testing.T) {
	tr, _, now := newScript(nil)
	s := NewSession(tr)
	if _, err := s.Run(context.Background(), ".npc evade", Options{Quiet: 500 * time.Millisecond, Deadline: 5 * time.Second, Now: now, AllowEmpty: true}); err != nil {
		t.Fatal(err)
	}
	if s.tailUntil.IsZero() {
		t.Fatal("the tail window was cleared after a quiet end with no line")
	}
}

// The battleground status answers with "TortoiseBots: "-prefixed rows that carry no token, and only its end row is
// tagged: with BareBody set the body rows are collected, the prefix is dropped and the end row ends the reply.
func TestTokenCollectorBareBodyAndModulePrefix(t *testing.T) {
	lines := []chat.Line{
		sys("TortoiseBots: bg: enabled=1 maps=wsg fill=1 queued=0 inside=2 events=3"),
		sys("TortoiseBots: bg bot=Mother role=- objective=- map=wsg instance=3 team=alliance alive=1 move_age=2s"),
		sys("TortoiseBots: bg bot=Other role=- objective=- map=wsg instance=3 team=alliance alive=1 move_age=2s #zzz"),
		sys("TortoiseBots: unrelated announcement"),
		sys("TortoiseBots: bg-end verb=status lines=2 #s1"),
	}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb bg status", Options{Token: "s1", EndKind: "bg-end", BareBody: "bg", Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !rep.Complete || rep.End != "bg-end" || len(rep.Lines) != 3 {
		t.Fatalf("reply = complete %v end %q lines %d (%v)", rep.Complete, rep.End, len(rep.Lines), rep.Raw)
	}
	if rep.Lines[2].Kind != "bg-end" || rep.Lines[1].Kind != "bg" {
		t.Fatalf("kinds = %q %q", rep.Lines[1].Kind, rep.Lines[2].Kind)
	}
	// Without BareBody the same text keeps the old rule: the body rows are not ours.
	tr2, _, now2 := newScript(lines)
	rep2, err := Run(context.Background(), tr2, ".tb bg status", Options{Token: "s1", EndKind: "bg-end", Now: now2})
	if err != nil || len(rep2.Lines) != 1 {
		t.Fatalf("no BareBody: err %v lines %d", err, len(rep2.Lines))
	}
}

// TestOneLineTokenReply is the module's one-line answer (the los record): the run ends on the first line that carries
// its token, another command's line is still not ours, and an accepted refusal still ends it as an error.
func TestOneLineTokenReply(t *testing.T) {
	lines := []chat.Line{
		sys("State: 4 bots online"),
		sys("los a=Tanka b=target map=0 los=1 dist=12.5 same_map=1 in_world=1 #zzz"),
		sys("los a=Tanka b=target map=0 los=1 dist=12.5 same_map=1 in_world=1 #s1"),
		sys("los a=Tanka b=target map=0 los=0 dist=40.0 same_map=1 in_world=1 #s1"),
	}
	tr, _, now := newScript(lines)
	rep, err := Run(context.Background(), tr, ".tb los Tanka target", Options{Token: "s1", OneLine: true, Now: now})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !rep.Complete || rep.End != "line" {
		t.Fatalf("reply = complete %v end %q, want complete at its line", rep.Complete, rep.End)
	}
	if len(rep.Lines) != 1 || rep.Lines[0].Kind != "los" || rep.Lines[0].Fields["los"] != "1" {
		t.Fatalf("lines = %v, want the one los line of this token", rep.Raw)
	}

	// Without OneLine the same answer is not complete: a token run waits for its end marker.
	tr2, _, now2 := newScript(lines)
	rep2, err2 := Run(context.Background(), tr2, ".tb los Tanka target", Options{Token: "s1", Now: now2})
	if !errors.Is(err2, ErrIncomplete) || rep2.Complete || len(rep2.Lines) != 2 {
		t.Fatalf("without OneLine: err %v complete %v lines %v", err2, rep2.Complete, rep2.Raw)
	}

	// A refusal this channel may take ends the run as its error, not as a line.
	tr3, _, now3 := newScript([]chat.Line{sys("Subcommand 'los' does not exist.")})
	rep3, err3 := Run(context.Background(), tr3, ".tb los Tanka target", Options{Token: "s1", OneLine: true, allowRefusal: true, Now: now3})
	if !errors.Is(err3, ErrSyntax) || rep3.End != "error" || len(rep3.Lines) != 1 {
		t.Fatalf("refusal: err %v end %q lines %d", err3, rep3.End, len(rep3.Lines))
	}
}

// timedTransport answers each sent line with lines at fixed offsets after the send, on a fake clock the pump advances,
// so a reply's late line can arrive after its run has ended.
type timedTransport struct {
	clock   *time.Time
	step    time.Duration
	answers map[string][]timedLine
	queue   []timedLine
	sentAt  []time.Time
}

type timedLine struct {
	after time.Duration
	at    time.Time
	text  string
	// typ is the chat line's type; the zero value is chat.TypeSystem, which is what a reply is made of.
	typ uint8
}

func (t *timedTransport) SendCommand(_ context.Context, line string) error {
	t.sentAt = append(t.sentAt, *t.clock)
	for _, a := range t.answers[line] {
		a.at = t.clock.Add(a.after)
		t.queue = append(t.queue, a)
	}
	return nil
}

func (t *timedTransport) Pump(ctx context.Context, feed func(chat.Line), done func() bool) error {
	for range 100000 {
		rest := t.queue[:0]
		for _, l := range t.queue {
			if !l.at.After(*t.clock) {
				feed(chat.Line{Type: l.typ, Text: l.text})
			} else {
				rest = append(rest, l)
			}
		}
		t.queue = rest
		if done() {
			return nil
		}
		*t.clock = t.clock.Add(t.step)
	}
	return nil
}

// TestSessionDrainsTheLateLinesOfAShortQuietReply: a run whose caller set a short quiet window ends before its second
// line; that line arrives while the next command's reply is being read. With TailQuiet the next run first drains until
// the normal window has passed, so its reply is its own line only.
func TestSessionDrainsTheLateLinesOfAShortQuietReply(t *testing.T) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first":  {{after: 100 * time.Millisecond, text: "FIRST one"}, {after: 400 * time.Millisecond, text: "FIRST two (late)"}},
		".second": {{after: 50 * time.Millisecond, text: "SECOND one"}},
	}}
	q := NewSession(tr)
	short := Options{Quiet: 150 * time.Millisecond, TailQuiet: 1500 * time.Millisecond, Deadline: 5 * time.Second, Now: now}
	rep, err := q.Run(context.Background(), ".first", short)
	if err != nil || len(rep.Raw) != 1 {
		t.Fatalf("the first run: %v %+v", err, rep)
	}
	rep, err = q.Run(context.Background(), ".second", short)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Raw) != 1 || rep.Raw[0] != "SECOND one" {
		t.Fatalf("the second reply is %q, want only its own line", rep.Raw)
	}
	if d := tr.sentAt[1].Sub(tr.sentAt[0]); d < 1600*time.Millisecond {
		t.Fatalf("the second line was sent %v after the first, before the first reply's normal window had passed", d)
	}
	// Without TailQuiet (the old behaviour) the late line is read as the second command's.
	clock = clock.Add(time.Hour)
	tr.queue = nil
	q = NewSession(tr)
	short.TailQuiet = 0
	q.Run(context.Background(), ".first", short)
	rep, _ = q.Run(context.Background(), ".second", short)
	if len(rep.Raw) != 2 {
		t.Fatalf("control: without TailQuiet the second reply is %q, expected the leaked late line too", rep.Raw)
	}
}

// TestSessionBeforeSendRunsAfterTheDrain: the hook runs on the channel after
// an earlier reply's tail was drained and before the line is written; an error
// sends nothing, so a caller can re-prove the world on the latest model.
func TestSessionBeforeSendRunsAfterTheDrainAndCanStopTheLine(t *testing.T) {
	clock := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first":  {{after: 100 * time.Millisecond, text: "FIRST one"}},
		".second": {{after: 50 * time.Millisecond, text: "SECOND one"}},
	}}
	q := NewSession(tr)
	short := Options{Quiet: 150 * time.Millisecond, TailQuiet: 1500 * time.Millisecond, Deadline: 5 * time.Second, Now: now}
	if _, err := q.Run(context.Background(), ".first", short); err != nil {
		t.Fatal(err)
	}
	checked := false
	opts := short
	opts.BeforeSend = func() error {
		checked = true
		if d := clock.Sub(tr.sentAt[0]); d < 1500*time.Millisecond {
			t.Errorf("BeforeSend ran %v after the first send, before the drain window ended", d)
		}
		return errors.New("the fight is no longer proved")
	}
	if _, err := q.Run(context.Background(), ".second", opts); err == nil || !strings.Contains(err.Error(), "no longer proved") {
		t.Fatalf("BeforeSend's error must end the run without a send: %v", err)
	}
	if !checked {
		t.Fatal("BeforeSend did not run")
	}
	if len(tr.sentAt) != 1 {
		t.Fatalf(".second was sent after BeforeSend refused it: %d sends", len(tr.sentAt))
	}
}

// TestSessionExclusiveRunWaitsTheDrainWithoutPumping: ExclusiveRun's caller is off the packet loop's goroutine, so it
// waits a pending drain window out instead of pumping, and its fn starts only after the window.
func TestSessionExclusiveRunWaitsTheDrainWithoutPumping(t *testing.T) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first": {{after: 100 * time.Millisecond, text: "FIRST one"}},
	}}
	q := NewSession(tr)
	q.sleep = func(d time.Duration) { clock = clock.Add(d) }
	if _, err := q.Run(context.Background(), ".first", Options{Quiet: 150 * time.Millisecond, TailQuiet: 1500 * time.Millisecond, Deadline: 5 * time.Second, Now: now}); err != nil {
		t.Fatal(err)
	}
	last := clock.Add(-150 * time.Millisecond) // the reply's last line
	pumps := 0
	tr2 := &countingPump{timedTransport: tr, n: &pumps}
	q.conn = tr2
	var at time.Time
	q.ExclusiveRun(context.Background(), Options{Now: now}, func() (*Reply, error) { at = clock; return &Reply{End: "echo"}, nil })
	if pumps != 0 {
		t.Fatalf("ExclusiveRun pumped %d times", pumps)
	}
	if at.Before(last.Add(1500 * time.Millisecond)) {
		t.Fatalf("fn ran %v after the last line, before the drain window", at.Sub(last))
	}
}

type countingPump struct {
	*timedTransport
	n *int
}

func (c *countingPump) Pump(ctx context.Context, feed func(chat.Line), done func() bool) error {
	*c.n++
	return c.timedTransport.Pump(ctx, feed, done)
}

// TestSessionNoDrainWhenNothingCanFollow: a silent line whose refusal window passed with nothing said, and a confirmed
// effect, leave no drain for the next run even with a short quiet window.
func TestSessionNoDrainWhenNothingCanFollow(t *testing.T) {
	o := Options{Quiet: 100 * time.Millisecond, TailQuiet: 1500 * time.Millisecond, Silent: true, Now: time.Now}
	for _, rep := range []*Reply{{End: "deadline"}, {End: "confirmed"}, nil} {
		q := NewSession(&timedTransport{})
		q.noteTail(rep, o)
		if !q.drainUntil.IsZero() {
			t.Fatalf("reply %+v armed a drain", rep)
		}
	}
	q := NewSession(&timedTransport{})
	q.noteTail(&Reply{End: "quiet", Raw: []string{"x"}, LastAt: time.Now()}, o)
	if q.drainUntil.IsZero() {
		t.Fatal("a reply ended by the short quiet window armed no drain")
	}
}

// TestSessionDrainsTheLateReplyOfAShortDeadline: a caller's wait_ms alone (quiet_ms unset) ends the run at the
// deadline, before a reply that arrives later; with TailQuiet the next run first drains the normal window, so it does
// not read that reply as its own.
func TestSessionDrainsTheLateReplyOfAShortDeadline(t *testing.T) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first":  {{after: 300 * time.Millisecond, text: "FIRST late"}},
		".second": {{after: 50 * time.Millisecond, text: "SECOND one"}},
	}}
	q := NewSession(tr)
	first := Options{Deadline: 50 * time.Millisecond, TailQuiet: DefaultQuiet, Now: now}
	rep, err := q.Run(context.Background(), ".first", first)
	if !errors.Is(err, ErrNoReply) || len(rep.Raw) != 0 {
		t.Fatalf("the first run: err %v, lines %q", err, rep.Raw)
	}
	second := Options{Deadline: 5 * time.Second, Now: now}
	rep, err = q.Run(context.Background(), ".second", second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Raw) != 1 || rep.Raw[0] != "SECOND one" {
		t.Fatalf("the second reply is %q, want only its own line", rep.Raw)
	}
	if d := tr.sentAt[1].Sub(tr.sentAt[0]); d < DefaultQuiet {
		t.Fatalf("the second line was sent %v after the first, before the first reply's normal window had passed", d)
	}
	// Without TailQuiet (the old behaviour) the late reply is read as the second command's.
	clock = clock.Add(time.Hour)
	tr.queue = nil
	q = NewSession(tr)
	first.TailQuiet = 0
	q.Run(context.Background(), ".first", first)
	rep, _ = q.Run(context.Background(), ".second", second)
	if len(rep.Raw) != 2 || rep.Raw[1] != "FIRST late" {
		t.Fatalf("control: without TailQuiet the second reply is %q, expected the leaked late line too", rep.Raw)
	}
}

// TestSessionDrainRestartsOnEachLateLine: the drain's cutoff moves with every line it reads, so a multi-line reply
// that spans the first cutoff is drained whole instead of its last line landing in the next command.
func TestSessionDrainRestartsOnEachLateLine(t *testing.T) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first": {
			{after: 0, text: "FIRST one"},
			{after: 900 * time.Millisecond, text: "FIRST two"},
			{after: 1600 * time.Millisecond, text: "FIRST three"},
		},
		".second": {{after: 50 * time.Millisecond, text: "SECOND one"}},
	}}
	q := NewSession(tr)
	rep, err := q.Run(context.Background(), ".first", Options{Quiet: 100 * time.Millisecond, TailQuiet: DefaultQuiet, Deadline: 5 * time.Second, Now: now})
	if err != nil || len(rep.Raw) != 1 {
		t.Fatalf("the first run: %v %q", err, rep.Raw)
	}
	rep, err = q.Run(context.Background(), ".second", Options{Deadline: 5 * time.Second, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Raw) != 1 || rep.Raw[0] != "SECOND one" {
		t.Fatalf("the second reply is %q, want only its own line", rep.Raw)
	}
	if d := tr.sentAt[1].Sub(tr.sentAt[0]); d < 3100*time.Millisecond {
		t.Fatalf("the second line was sent %v after the first, before the last late line had its quiet window", d)
	}
}

// TestSessionDrainIgnoresOrdinaryChat: only a line the next collector could take (system text) restarts the drain's
// quiet window; party and world chat during it does not, so bots talking in a dungeon cannot hold the next command to
// the cap.
func TestSessionDrainIgnoresOrdinaryChat(t *testing.T) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	// Party and world chat inside the first window: the drain still ends when noteTail said it would.
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first": {
			{after: 0, text: "FIRST one"},
			{after: 900 * time.Millisecond, text: "party talk", typ: chat.TypeParty},
			{after: 1400 * time.Millisecond, text: "world talk", typ: chat.TypeChannel},
		},
		".second": {{after: 50 * time.Millisecond, text: "SECOND one"}},
	}}
	q := NewSession(tr)
	rep, err := q.Run(context.Background(), ".first", Options{Quiet: 100 * time.Millisecond, TailQuiet: DefaultQuiet, Deadline: 5 * time.Second, Now: now})
	if err != nil || len(rep.Raw) != 1 {
		t.Fatalf("the first run: %v %q", err, rep.Raw)
	}
	rep, err = q.Run(context.Background(), ".second", Options{Deadline: 5 * time.Second, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Raw) != 1 || rep.Raw[0] != "SECOND one" {
		t.Fatalf("the second reply is %q, want only its own line", rep.Raw)
	}
	if d := tr.sentAt[1].Sub(tr.sentAt[0]); d != DefaultQuiet {
		t.Fatalf("the second line was sent %v after the first; chat during the drain moved the window", d)
	}
	// A system line inside the window moves the cutoff (here to 2900 ms); the party line after it does not extend it
	// further (to 3500 ms), so the next command goes out at the cutoff the system line set.
	clock = clock.Add(time.Hour)
	tr = &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first": {
			{after: 0, text: "FIRST one"},
			{after: 900 * time.Millisecond, text: "party talk", typ: chat.TypeParty},
			{after: 1400 * time.Millisecond, text: "FIRST two"},
			{after: 2000 * time.Millisecond, text: "party late", typ: chat.TypeParty},
		},
		".third": {{after: 50 * time.Millisecond, text: "THIRD one"}},
	}}
	q = NewSession(tr)
	if _, err := q.Run(context.Background(), ".first", Options{Quiet: 100 * time.Millisecond, TailQuiet: DefaultQuiet, Deadline: 5 * time.Second, Now: now}); err != nil {
		t.Fatal(err)
	}
	rep, err = q.Run(context.Background(), ".third", Options{Deadline: 5 * time.Second, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Raw) != 1 || rep.Raw[0] != "THIRD one" {
		t.Fatalf("the third reply is %q, want only its own line", rep.Raw)
	}
	if d := tr.sentAt[1].Sub(tr.sentAt[0]); d != 2900*time.Millisecond {
		t.Fatalf("the third line was sent %v after the first, want the 2900 ms cutoff the system line set", d)
	}
}

// TestSessionDrainCapFailsBeforeSending: a tail that never goes quiet is cut at MaxDrain; the run that would have
// sent fails with ErrDrainTimeout and nothing goes out, while the last line's cutoff stays for the run after it.
func TestSessionDrainCapFailsBeforeSending(t *testing.T) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	first := []timedLine{{after: 10 * time.Millisecond, text: "FIRST one"}}
	for i := 1; i <= 30; i++ {
		first = append(first, timedLine{after: time.Duration(i) * time.Second, text: "stream"})
	}
	tr := &timedTransport{clock: &clock, step: 10 * time.Millisecond, answers: map[string][]timedLine{
		".first":  first,
		".second": {{after: 50 * time.Millisecond, text: "SECOND one"}},
		".third":  {{after: 50 * time.Millisecond, text: "THIRD one"}},
	}}
	q := NewSession(tr)
	if _, err := q.Run(context.Background(), ".first", Options{Quiet: 100 * time.Millisecond, TailQuiet: DefaultQuiet, Deadline: 5 * time.Second, Now: now}); err != nil {
		t.Fatal(err)
	}
	start := clock
	rep, err := q.Run(context.Background(), ".second", Options{Deadline: 5 * time.Second, Now: now})
	if !errors.Is(err, ErrDrainTimeout) || rep != nil {
		t.Fatalf("the capped drain: err %v rep %v", err, rep)
	}
	if len(tr.sentAt) != 1 {
		t.Fatalf("the capped run sent %v", tr.sentAt)
	}
	if want := start.Add(MaxDrain); !clock.Equal(want) {
		t.Fatalf("the drain stopped at %s, want the cap at %s", clock, want)
	}
	// The last late line moved the cutoff past the cap: once the stream stops, the next run drains that and sends.
	cutoff := q.drainUntil
	if !cutoff.After(clock) {
		t.Fatalf("the capped drain kept the cutoff %s, want the last late line's window", cutoff)
	}
	rep, err = q.Run(context.Background(), ".third", Options{Deadline: 5 * time.Second, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Raw) != 1 || rep.Raw[0] != "THIRD one" {
		t.Fatalf("the third reply is %q", rep.Raw)
	}
	if len(tr.sentAt) != 2 || !tr.sentAt[1].Equal(cutoff) {
		t.Fatalf("the third line went out at %v, want the kept cutoff %s", tr.sentAt, cutoff)
	}
}
