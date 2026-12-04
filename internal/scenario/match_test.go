package scenario

import (
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/events"
)

// TestMatcherReadsTheRawSystemLine pins the G1 gotcha: a system event's text
// is colour-stripped and loses |r, so matchers read data.raw instead.
func TestMatcherReadsTheRawSystemLine(t *testing.T) {
	e := events.Event{
		Kind: events.KindSystem,
		Text: "TBM:RUN|zulfarrakunning|76/247|use_on|done",
		Data: map[string]any{"raw": "TBM:RUN|zulfarrak|running|76/247|use_on|done"},
	}
	if got := eventLine(e); got != "TBM:RUN|zulfarrak|running|76/247|use_on|done" {
		t.Fatalf("line %q", got)
	}
	m, err := Matcher{Kind: "system", Match: `^TBM:RUN\|zulfarrak\|running\|`}.compile(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.matches(e) {
		t.Fatal("raw system line does not match")
	}
	plain := events.Event{Kind: events.KindSystem, Text: "hello"}
	if got := eventLine(plain); got != "hello" {
		t.Fatalf("line %q", got)
	}
}

// TestMatcherReadsThePartyState pins that a party row's packet state is matchable: a live invite names the bot in
// its text and says "invite" only in data, and the quest scenario has no bot name to match.
func TestMatcherReadsThePartyState(t *testing.T) {
	m, err := Matcher{Kind: "party", Match: "invite"}.compile(nil)
	if err != nil {
		t.Fatal(err)
	}
	invite := events.Event{Kind: events.KindParty, Source: "Botname", Text: "Botname", Data: map[string]any{"state": "invite"}}
	if !m.matches(invite) {
		t.Fatalf("line %q does not match", eventLine(invite))
	}
	roster := events.Event{Kind: events.KindParty, Text: "Botname", Data: map[string]any{"state": "roster"}}
	if m.matches(roster) {
		t.Fatalf("line %q matches an invite", eventLine(roster))
	}
}

// TestMatcherAddonPrefixAndChannel pins addon matching on prefix and channel.
func TestMatcherAddonPrefixAndChannel(t *testing.T) {
	e := addonEvent("S2C_GROUPS_LIST_UPDATE;start", "TW_LFG", "guild")
	yes, err := Matcher{Kind: "addon", Prefix: "TW_LFG", Channel: "guild", Match: "."}.compile(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !yes.matches(e) {
		t.Fatal("TW_LFG/guild does not match")
	}
	for _, m := range []Matcher{
		{Kind: "addon", Prefix: "TBM", Match: "."},
		{Kind: "addon", Prefix: "TW_LFG", Channel: "party", Match: "."},
		{Kind: "system", Prefix: "TW_LFG", Match: "."},
	} {
		c, err := m.compile(nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.matches(e) {
			t.Fatalf("%+v matches", m)
		}
	}
}

// TestMatcherSourceTakesAVar: a matcher's source names a ${var} (a bot the scenario was given or saved); it compared
// the text "${wb1}" with the event's source and never matched.
func TestMatcherSourceTakesAVar(t *testing.T) {
	e := events.Event{Kind: "guild", Source: "Rinkum", Text: "joined"}
	m, err := Matcher{Kind: "guild", Source: "${bot}", Match: "^joined$"}.compile(map[string]string{"bot": "Rinkum"})
	if err != nil {
		t.Fatal(err)
	}
	if !m.matches(e) {
		t.Fatal("source ${bot} = Rinkum does not match the event from Rinkum")
	}
	m, _ = Matcher{Kind: "guild", Source: "${bot}"}.compile(map[string]string{"bot": "Other"})
	if m.matches(e) {
		t.Fatal("source ${bot} = Other matched the event from Rinkum")
	}
	if _, err := (Matcher{Kind: "guild", Source: "${unset}"}).compile(map[string]string{}); err == nil {
		t.Fatal("an unset var in source compiled")
	}
}

// TestMatcherRefusesAFilterThatExpandsToEmpty: an empty source, prefix, channel or match means "no filter", so a
// filter that was set but expands to an empty saved var would match every sender's event; compile refuses it.
func TestMatcherRefusesAFilterThatExpandsToEmpty(t *testing.T) {
	vars := map[string]string{"bot": ""}
	for _, m := range []Matcher{
		{Kind: "guild", Source: "${bot}"},
		{Kind: "addon", Prefix: "${bot}"},
		{Kind: "addon", Channel: "${bot}"},
		{Kind: "guild", Match: "${bot}"},
	} {
		if _, err := m.compile(vars); err == nil || !strings.Contains(err.Error(), "${bot} is empty") {
			t.Fatalf("%+v: got %v", m, err)
		}
	}
	// A filter left unset is still no filter.
	if _, err := (Matcher{Kind: "guild"}).compile(vars); err != nil {
		t.Fatal(err)
	}
}

// TestMatcherRefusesAnEmptyVarInsideAFilter: an empty var inside other text widens a match too ("joined ${bot}" with
// bot "" would match "joined Other"); compile refuses it.
func TestMatcherRefusesAnEmptyVarInsideAFilter(t *testing.T) {
	_, err := Matcher{Kind: "guild", Match: "^joined ${bot}$"}.compile(map[string]string{"bot": ""})
	if err == nil || !strings.Contains(err.Error(), "${bot} is empty") {
		t.Fatalf("got %v", err)
	}
}

// TestMatcherDollarDollarIsALiteralDollar: "$$" writes a "$" in a filter, and "$${x}" names no var, so it needs none.
func TestMatcherDollarDollarIsALiteralDollar(t *testing.T) {
	m, err := Matcher{Kind: "chat", Source: "$${x}"}.compile(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if !m.matches(events.Event{Kind: "chat", Source: "${x}"}) {
		t.Fatal(`source "$${x}" does not match the sender "${x}"`)
	}
	if r := refs("a $${x} b ${y}"); len(r) != 1 || r[0] != "y" {
		t.Fatalf("refs %q", r)
	}
	// In a match (a regex) "$$" must be the literal dollar, not RE2's anchor.
	m, err = Matcher{Kind: "chat", Match: "^price: $$5$"}.compile(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if !m.matches(events.Event{Kind: "chat", Text: "price: $5"}) {
		t.Fatal("match \"^price: $$5$\" does not match \"price: $5\"")
	}
}
