package botcmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command"
)

// The module's revive reply lines, verbatim, as its player command writes them. The strings are copied from the
// module's own answers (a raise, its `here` note and its refusals), never built here: a line this layer cannot read
// is a bug, and a line it reads differently from the module is worse.
func TestReviveReplies(t *testing.T) {
	cases := []struct {
		name string
		line string
		want Reply
	}{
		{"raised", "TortoiseBots: revive Botone: ok raised with full health and mana",
			Reply{Verb: "revive", Bot: "Botone", OK: true, Text: "raised with full health and mana"}},
		{"raised here", "TortoiseBots: revive Botone: ok raised with full health and mana; it arrives next to you",
			Reply{Verb: "revive", Bot: "Botone", OK: true, Text: "raised with full health and mana; it arrives next to you"}},
		{"raised not brought", "TortoiseBots: revive Botone: ok raised with full health and mana; not brought: no-path: the way is closed",
			Reply{Verb: "revive", Bot: "Botone", OK: true, Text: "raised with full health and mana; not brought: no-path: the way is closed"}},
		{"off", "TortoiseBots: revive: refused revive-off: revive is off on this server",
			Reply{Verb: "revive", Code: ReviveOff, Text: "revive is off on this server"}},
		{"not dead", "TortoiseBots: revive: refused not-dead: nothing to raise",
			Reply{Verb: "revive", Code: ReviveNotDead, Text: "nothing to raise"}},
		{"hardcore", "TortoiseBots: revive: refused hardcore: death is permanent on this realm",
			Reply{Verb: "revive", Code: ReviveHardcore, Text: "death is permanent on this realm"}},
		{"battleground", "TortoiseBots: revive: refused in-battleground: a battleground is no place to raise a bot",
			Reply{Verb: "revive", Code: ReviveBattleground, Text: "a battleground is no place to raise a bot"}},
		{"teleporting", "TortoiseBots: revive: refused teleporting: that bot is being teleported; try again when it lands",
			Reply{Verb: "revive", Code: ReviveTeleporting, Text: "that bot is being teleported; try again when it lands"}},
		{"requester dead", "TortoiseBots: revive: refused requester-dead: you are dead; you must be alive to revive",
			Reply{Verb: "revive", Code: ReviveRequesterDead, Text: "you are dead; you must be alive to revive"}},
		{"in combat", "TortoiseBots: revive: refused in-combat: revive is out of combat for both of you",
			Reply{Verb: "revive", Code: ReviveInCombat, Text: "revive is out of combat for both of you"}},
		{"wait", "TortoiseBots: revive: refused on-cooldown: that bot was raised moments ago; try again in 300 s",
			Reply{Verb: "revive", Code: ReviveWait, Text: "that bot was raised moments ago; try again in 300 s"}},
		{"here requester dead", "TortoiseBots: revive: refused requester-dead: you are dead; you must be alive to bring a bot here",
			Reply{Verb: "revive", Code: ReviveRequesterDead, Text: "you are dead; you must be alive to bring a bot here"}},
		{"here battleground", "TortoiseBots: revive: refused in-battleground: a battleground is not a place to summon to or from",
			Reply{Verb: "revive", Code: ReviveBattleground, Text: "a battleground is not a place to summon to or from"}},
		{"here teleporting", "TortoiseBots: revive: refused teleporting: you are being teleported; bring it over when you land",
			Reply{Verb: "revive", Code: ReviveTeleporting, Text: "you are being teleported; bring it over when you land"}},
		{"here in flight", "TortoiseBots: revive: refused in-flight: you ride a taxi; bring it over when you land",
			Reply{Verb: "revive", Code: ReviveInFlight, Text: "you ride a taxi; bring it over when you land"}},
		{"here wait", "TortoiseBots: revive: refused on-cooldown: that bot was summoned moments ago; try again in 42 s",
			Reply{Verb: "revive", Code: ReviveWait, Text: "that bot was summoned moments ago; try again in 42 s"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ParseReply(c.line)
			if !ok {
				t.Fatalf("%q is not read as a reply", c.line)
			}
			if got != c.want {
				t.Fatalf("%q parsed %+v; want %+v", c.line, got, c.want)
			}
			rep, err := Classify(&command.Reply{RawText: []string{c.line}}, VerbRevive, "Botone")
			if err != nil {
				t.Fatalf("Classify(%q): %v", c.line, err)
			}
			if rep != c.want {
				t.Fatalf("Classify(%q) = %+v; want %+v", c.line, rep, c.want)
			}
			if c.want.OK {
				return
			}
			if !errors.Is(got.Err(), ErrRefused) {
				t.Fatalf("a refusal's Err() = %v; want ErrRefused", got.Err())
			}
		})
	}
}

// TestReviveWaitLeft proves the wait a refusal names is read in seconds, and that a text without one is no wait.
func TestReviveWaitLeft(t *testing.T) {
	for _, c := range []struct {
		text string
		want time.Duration
		ok   bool
	}{
		{"that bot was raised moments ago; try again in 300 s", 300 * time.Second, true},
		{"that bot was summoned moments ago; try again in 42 s", 42 * time.Second, true},
		{"you ride a taxi; bring it over when you land", 0, false},
		{"try again in soon s", 0, false},
		{"try again in 86401 s", 0, false},
		{"try again in 99999999999999999999 s", 0, false},
		{"", 0, false},
	} {
		got, ok := WaitLeft(c.text)
		if got != c.want || ok != c.ok {
			t.Fatalf("WaitLeft(%q) = %v, %v; want %v, %v", c.text, got, ok, c.want, c.ok)
		}
	}
}

// reviveRunner records the request and answers the scripted lines.
type reviveRunner struct {
	lines []string
	at    []string
}

func (r *reviveRunner) Run(_ context.Context, line string, _ command.Options) (*command.Reply, error) {
	r.at = append(r.at, line)
	return &command.Reply{RawText: r.lines}, nil
}

// TestClientRevive proves the request line and the name's normalisation: `here` is the one argument, and a refusal is
// both the reply and the error.
func TestClientRevive(t *testing.T) {
	r := &reviveRunner{lines: []string{"TortoiseBots: revive Botone: ok raised with full health and mana; it arrives next to you"}}
	c := &Client{run: r}
	rep, err := c.Revive(context.Background(), "botone", true)
	if err != nil {
		t.Fatalf("Revive: %v", err)
	}
	if len(r.at) != 1 || r.at[0] != ".bot revive Botone here" {
		t.Fatalf("request = %v; want .bot revive Botone here", r.at)
	}
	if !rep.OK || rep.Bot != "Botone" {
		t.Fatalf("reply = %+v; want Botone's raise", rep)
	}

	r.lines = []string{"TortoiseBots: revive: refused in-combat: revive is out of combat for both of you"}
	rep, err = c.Revive(context.Background(), "Botone", false)
	if r.at[1] != ".bot revive Botone" {
		t.Fatalf("request = %q; want .bot revive Botone", r.at[1])
	}
	if !errors.Is(err, ErrRefused) || rep.Code != ReviveInCombat {
		t.Fatalf("refusal = %+v, %v; want in-combat and ErrRefused", rep, err)
	}
	if rep.Err() == nil || rep.Err().Error() != `botcmd: the bot module refused the request: in-combat: revive is out of combat for both of you` {
		t.Fatalf("refusal error = %v", rep.Err())
	}
}

// TestLineRevive proves the revive shapes: a bot with or without `here`, normalised, and nothing else.
func TestLineRevive(t *testing.T) {
	for _, c := range []struct {
		bot, arg, want string
		bad            bool
	}{
		{bot: "botone", want: ".bot revive Botone"},
		{bot: "BOTTWO", arg: "here", want: ".bot revive Bottwo here"},
		{bot: "Botone", arg: "now", bad: true},
		{bot: "Botone", arg: "Here", bad: true},
		{bad: true},
	} {
		got, err := Line(VerbRevive, c.bot, c.arg)
		if c.bad {
			if err == nil {
				t.Errorf("Line(revive, %q, %q) = %q; want an error", c.bot, c.arg, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("Line(revive, %q, %q) = %q, %v; want %q", c.bot, c.arg, got, err, c.want)
		}
	}
	if _, ok := ParseVerb("revive"); !ok {
		t.Fatal("revive is not a known verb")
	}
}
