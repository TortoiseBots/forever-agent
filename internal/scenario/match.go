package scenario

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pjerra/forever-agent/internal/events"
)

// compileRegexp compiles an already-expanded pattern.
func compileRegexp(pat string) (*regexp.Regexp, error) { return regexp.Compile(pat) }

// sortStrings sorts step description keys without importing sort everywhere.
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// eventLine is the line a matcher reads: system events come raw (the
// stripped text loses "|r" out of fields such as "|removing", and G1's
// TBM:RUN|zulfarrak|running lost a field to plain text); every other kind
// reads text. Same rule as tbm.Line.
func eventLine(e events.Event) string {
	if e.Kind == events.KindSystem {
		if raw, ok := e.Data["raw"].(string); ok {
			return raw
		}
	}
	// A party row's text is the name the packet carried (the inviter for an invite); its packet state ("invite",
	// "roster", ...) is in data, so a scenario can wait for an invite without knowing the bot's name.
	if e.Kind == events.KindParty {
		if state, ok := e.Data["state"].(string); ok && state != "" && !strings.Contains(e.Text, state) {
			return e.Text + " " + state
		}
	}
	return e.Text
}

// matcher is a compiled Matcher: the match regexp plus the field filters.
type matcher struct {
	kind, prefix, channel, source string
	re                            *regexp.Regexp
}

// compile expands vars in the match (regex-quoted, so a name with a dot
// cannot match anything) and compiles it. source, prefix and channel take
// ${vars} too; they compare as plain text, so they expand unquoted. A field
// that was set but expands to empty is an error: empty means "no filter", so
// an empty saved var would widen the matcher to every event.
func (m Matcher) compile(vars map[string]string) (*matcher, error) {
	fields := [4]struct{ name, tmpl string }{{"match", m.Match}, {"source", m.Source}, {"prefix", m.Prefix}, {"channel", m.Channel}}
	var out [4]string
	for i, f := range fields {
		if f.tmpl == "" {
			continue
		}
		x, err := expand(f.tmpl, vars, f.name == "match")
		if err != nil {
			return nil, err
		}
		// An empty var widens the filter even inside other text ("joined ${bot}" becomes "joined ", which matches
		// any "joined ..."), so any empty var in a filter is refused, not only a field that is nothing but the var.
		for _, r := range refs(f.tmpl) {
			if vars[r] == "" {
				return nil, fmt.Errorf("scenario: %s %q: ${%s} is empty, which would widen the filter to other events", f.name, f.tmpl, r)
			}
		}
		if x == "" {
			return nil, fmt.Errorf("scenario: %s %q expands to an empty string, which would match every event", f.name, f.tmpl)
		}
		out[i] = x
	}
	var re *regexp.Regexp
	if out[0] != "" {
		var err error
		re, err = regexp.Compile(out[0])
		if err != nil {
			return nil, err
		}
	}
	return &matcher{kind: m.Kind, source: out[1], prefix: out[2], channel: out[3], re: re}, nil
}

func (m *matcher) matches(e events.Event) bool {
	if m.kind != "" && e.Kind != m.kind {
		return false
	}
	if m.kind == "addon" || m.prefix != "" {
		if e.Kind != events.KindAddon {
			return false
		}
		if m.prefix != "" {
			p, _ := e.Data["prefix"].(string)
			if p != m.prefix {
				return false
			}
		}
	}
	if m.channel != "" {
		var typ string
		if e.Kind == events.KindAddon {
			typ, _ = e.Data["type"].(string)
		} else {
			if d := e.Data; d != nil {
				typ, _ = d["type"].(string)
			}
		}
		if typ != m.channel {
			return false
		}
	}
	if m.source != "" && !strings.EqualFold(e.Source, m.source) {
		return false
	}
	if m.re != nil && !m.re.MatchString(eventLine(e)) {
		return false
	}
	return true
}
