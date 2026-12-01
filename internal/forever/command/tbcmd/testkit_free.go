package tbcmd

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/forever/command"
)

// The test kit's free-text commands: the setup words the module answers in
// plain server text, not the v2 grammar (TB-COMMANDS section 2): `create`,
// `login`, `logout`, `group`, `ungroup`, `engine`, `level`, `train`, `hurt`,
// `power`, `rage`, `additem`, `use`, `spells`, `spellscan`, `where`,
// `cast`, `castfail`, `castlog`. Each method sends through the same Runner as
// the typed calls (a fresh token per call), and the answer's acceptance is
// always a read-back through the typed reports: `State` for online and
// grouped, `party` for the roster, the units model for hp, and `Learn`/
// `ItemScan` style records for spells and items. A refusal is the server's
// message text in a TestkitRefused error; a transport or collector error is
// returned as is.

// TestkitRefused is a free-text `.tb` command's refusal: the server's own
// message text (its wording is the core's and the module's, never this
// layer's), kept whole for the evidence.
type TestkitRefused struct {
	Cmd  string
	Text string
}

func (e *TestkitRefused) Error() string {
	if e.Text == "" {
		return fmt.Sprintf("tbcmd: .tb %s refused", e.Cmd)
	}
	return fmt.Sprintf("tbcmd: .tb %s refused: %s", e.Cmd, e.Text)
}

// looksLikeRefusal classifies the server's free-text answer: a line that
// reads like a refusal (the wording of RequireBot, the GM side and the core)
// refuses, anything else that proves the change holds accepts. The matcher is
// deliberately word-level: the server's wording is its own, and matching a
// whole sentence would pin text the module never promised.
var refusalWords = []string{
	"not-a-bot", "not a bot", "not-a-player", "not in the world", "not logged in",
	"not created", "not logged", "not grouped", "not ungrouped", "no such player",
	"no character named", "that name is not allowed", "is not a logged-in bot",
	"real player's character", "only the core's", "not taught", "not stored",
	"bags full", "does not exist", "the item was not stored", "dead",
	"the percent must be", "the level must be", "usage:", "is dead",
	"refused", "refuse", "cannot", "can't", "failed", "fail", "no permission",
	"unknown command", "incorrect syntax", "not confirmed",
}

// IsRefusal reports whether err is a *TestkitRefused.
func IsRefusal(err error) bool {
	_, ok := asTestkitRefused(err)
	return ok
}

func asTestkitRefused(err error) (*TestkitRefused, bool) {
	for e := err; e != nil; {
		if t, ok := e.(*TestkitRefused); ok {
			return t, true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return nil, false
		}
		e = u.Unwrap()
	}
	return nil, false
}

// looksLikeRefusal is true when the server's text reads like a refusal.
func looksLikeRefusal(text string) bool {
	lower := strings.ToLower(text)
	for _, w := range refusalWords {
		if strings.Contains(lower, strings.ToLower(w)) {
			return true
		}
	}
	return false
}

// freeTextLines sends one tokenless plain-text `.tb` line and returns every
// visible answer line (the collector's tokenless tail, server noise dropped).
// The login uses it whole: the module's "that bot is already logged in or
// loading" names no bot, and a subject filter would drop the one line the
// caller must see.
func (c *Client) freeTextLines(ctx context.Context, line string) ([]string, *command.Reply, error) {
	o := c.Base
	o.Token = ""
	o.EndKind = ""
	rep, err := c.run.Run(ctx, line, o)
	if err != nil {
		return nil, rep, err
	}
	if rep == nil {
		return nil, nil, fmt.Errorf("%w: .tb %s: no reply", ErrBadReport, line)
	}
	return dropServerNoise(rep.Raw), rep, nil
}

// freeTextNamed sends one tokenless plain-text `.tb` line and returns the
// server's visible answer lines (the collector's tokenless tail), narrowed
// to the lines that name
// the command's subject: the tokenless channel also carries other lines
// (a GM probe block, a concurrent typed reply), and a refusal matcher must
// not read those as this command's answer. Lines that name nobody are
// dropped; an empty answer is not a refusal (the caller's read-back decides).
func (c *Client) freeTextNamed(ctx context.Context, line, name string) ([]string, *command.Reply, error) {
	lines, rep, err := c.freeTextLines(ctx, line)
	if err != nil {
		return nil, rep, err
	}
	if name != "" {
		lines = namedOnly(lines, name)
	}
	return lines, rep, nil
}

// namedOnly keeps the lines that name subject (case-insensitive).
func namedOnly(lines []string, subject string) []string {
	needle := strings.ToLower(subject)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.Contains(strings.ToLower(l), needle) {
			out = append(out, l)
		}
	}
	return out
}

// dropServerNoise removes lines the command channel sends beside the answer:
// the GM probe's help block (the serve confirms the GM channel once per
// session, and a late block can land in the next reply) and the login
// welcome. They contain words a refusal matcher reads as a refusal, but the
// command itself answered.
func dropServerNoise(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "### USAGE:"),
			strings.HasPrefix(t, "|- "),
			strings.HasPrefix(t, "Possible subcommands:"),
			strings.HasPrefix(t, "Welcome to a TrinityCore server."):
			continue
		}
		out = append(out, line)
	}
	return out
}

// FreeTextCreate sends `.tb create <account> <name> <race id> <class id>
// [gender]`: a new level 1 character. The acceptance is the server's own
// "created" line; anything reading like a refusal (a taken name, a bad
// race/class) is a *TestkitRefused. The caller proves the character with a
// typed read-back (login + `State`).
func (c *Client) FreeTextCreate(ctx context.Context, account, name string, raceID, classID uint8, gender *uint8) ([]string, error) {
	if strings.TrimSpace(account) == "" {
		return nil, fmt.Errorf("tbcmd: create needs an account")
	}
	setup, err := setupName("create", name)
	if err != nil {
		return nil, err
	}
	line := ".tb create " + account + " " + setup + " " + strconv.Itoa(int(raceID)) + " " + strconv.Itoa(int(classID))
	if gender != nil {
		if *gender > 1 {
			return nil, fmt.Errorf("tbcmd: create gender is 0 or 1 (got %d)", *gender)
		}
		line += " " + strconv.Itoa(int(*gender))
	}
	raws, rep, err := c.freeTextNamed(ctx, line, name)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "create", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) || !strings.Contains(strings.ToLower(joined), "created") {
		return raws, &TestkitRefused{Cmd: "create", Text: joined}
	}
	return raws, nil
}

// FreeTextLogin sends `.tb login <character> [master]`: the character joins
// the world as a bot. The acceptance is the server's "logging in" line; the
// caller proves it with `State` (the bot reads back online).
func (c *Client) FreeTextLogin(ctx context.Context, name, master string) ([]string, error) {
	setup, err := setupName("login", name)
	if err != nil {
		return nil, err
	}
	line := ".tb login " + setup
	if strings.TrimSpace(master) != "" {
		m, err := setupName("login", master)
		if err != nil {
			return nil, err
		}
		line += " " + m
	}
	raws, rep, err := c.freeTextLines(ctx, line)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "login", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) || !strings.Contains(strings.ToLower(joined), "logging in") {
		return raws, &TestkitRefused{Cmd: "login", Text: joined}
	}
	return raws, nil
}

// FreeTextLogout sends `.tb logout <character>`: the bot leaves.
func (c *Client) FreeTextLogout(ctx context.Context, name string) ([]string, error) {
	setup, err := setupName("login", name)
	if err != nil {
		return nil, err
	}
	raws, rep, err := c.freeTextNamed(ctx, ".tb logout "+setup, name)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "logout", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return raws, &TestkitRefused{Cmd: "logout", Text: joined}
	}
	return raws, nil
}

// FreeTextGroup sends `.tb group <bot> <master>`: the bot joins the master's
// party (the master leads). The caller proves it with `Party` (the bot reads
// back in the party list).
func (c *Client) FreeTextGroup(ctx context.Context, bot, master string) ([]string, error) {
	b, err := setupName("group", bot)
	if err != nil {
		return nil, err
	}
	m, err := setupName("group", master)
	if err != nil {
		return nil, err
	}
	raws, rep, err := c.freeTextNamed(ctx, ".tb group "+b+" "+m, b)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "group", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) || !strings.Contains(strings.ToLower(joined), "joined the party") {
		return raws, &TestkitRefused{Cmd: "group", Text: joined}
	}
	return raws, nil
}

// FreeTextUngroup sends `.tb ungroup <bot>`.
func (c *Client) FreeTextUngroup(ctx context.Context, bot string) ([]string, error) {
	b, err := setupName("group", bot)
	if err != nil {
		return nil, err
	}
	raws, rep, err := c.freeTextNamed(ctx, ".tb ungroup "+b, b)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "ungroup", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return raws, &TestkitRefused{Cmd: "ungroup", Text: joined}
	}
	return raws, nil
}

// FreeTextEngine sends `.tb engine <character> on|off`: the bot runs the
// real engine or the spike behaviour. The caller proves it with `State` (the
// engine=yes/no read-back).
func (c *Client) FreeTextEngine(ctx context.Context, name string, on bool) ([]string, error) {
	setup, err := setupName("engine", name)
	if err != nil {
		return nil, err
	}
	word := "off"
	if on {
		word = "on"
	}
	raws, rep, err := c.freeTextNamed(ctx, ".tb engine "+setup+" "+word, name)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "engine", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return raws, &TestkitRefused{Cmd: "engine", Text: joined}
	}
	return raws, nil
}

// FreeTextLevel sends `.tb level <bot> <1-60>`: the core's own level-up path.
// The caller proves it with the units model (the level reads back).
func (c *Client) FreeTextLevel(ctx context.Context, name string, level uint8) ([]string, error) {
	setup, err := setupName("level", name)
	if err != nil {
		return nil, err
	}
	if level < 1 || level > 60 {
		return nil, fmt.Errorf("tbcmd: level must be 1 to 60 (got %d)", level)
	}
	raws, rep, err := c.freeTextNamed(ctx, ".tb level "+setup+" "+strconv.Itoa(int(level)), name)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "level", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) || !strings.Contains(strings.ToLower(joined), "is level") {
		return raws, &TestkitRefused{Cmd: "level", Text: joined}
	}
	return raws, nil
}

// FreeTextTrain sends `.tb train <bot>`: the class-trainer + skill-line
// passes. The caller proves it with a `Learn` of the kit read-back (the
// spells read back known).
func (c *Client) FreeTextTrain(ctx context.Context, name string) ([]string, error) {
	setup, err := setupName("train", name)
	if err != nil {
		return nil, err
	}
	raws, rep, err := c.freeTextNamed(ctx, ".tb train "+setup, name)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "train", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return raws, &TestkitRefused{Cmd: "train", Text: joined}
	}
	return raws, nil
}

// FreeTextHurt sends `.tb hurt [<character>] <pct>`: the character's health
// to that percent of its maximum (at least 1). An empty name is the no-name
// form for the sender's own character. The caller proves it with the units
// model (hp/max_hp reads back at the percent).
func (c *Client) FreeTextHurt(ctx context.Context, target string, pct uint8) ([]string, error) {
	if pct > 100 {
		return nil, fmt.Errorf("tbcmd: hurt percent must be 0 to 100 (got %d)", pct)
	}
	line := ".tb hurt " + strconv.Itoa(int(pct))
	if strings.TrimSpace(target) != "" {
		setup, err := setupName("hurt", target)
		if err != nil {
			return nil, err
		}
		line = ".tb hurt " + setup + " " + strconv.Itoa(int(pct))
	}
	raws, rep, err := c.freeTextNamed(ctx, line, target)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "hurt", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) || !strings.Contains(strings.ToLower(joined), "health is") {
		return raws, &TestkitRefused{Cmd: "hurt", Text: joined}
	}
	return raws, nil
}

// FreeTextPower sends `.tb power [<character>] mana|rage|energy <pct>`: that
// power to the percent of its maximum. An empty name is the no-name form for
// the sender's own character. The caller proves it with the units model.
func (c *Client) FreeTextPower(ctx context.Context, target, kind string, pct uint8) ([]string, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "mana", "rage", "energy":
	default:
		return nil, fmt.Errorf("tbcmd: power kind %q is not mana, rage or energy", kind)
	}
	if pct > 100 {
		return nil, fmt.Errorf("tbcmd: power percent must be 0 to 100 (got %d)", pct)
	}
	line := ".tb power " + kind + " " + strconv.Itoa(int(pct))
	if strings.TrimSpace(target) != "" {
		setup, err := setupName("power", target)
		if err != nil {
			return nil, err
		}
		line = ".tb power " + setup + " " + kind + " " + strconv.Itoa(int(pct))
	}
	raws, rep, err := c.freeTextNamed(ctx, line, target)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "power", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) || !strings.Contains(strings.ToLower(joined), "is ") {
		return raws, &TestkitRefused{Cmd: "power", Text: joined}
	}
	return raws, nil
}

// FreeTextAddItem sends `.tb additem <bot> <item id> [count]`: a new item
// into the bags. The caller proves it with `ItemScan` (the count reads back).
func (c *Client) FreeTextAddItem(ctx context.Context, bot string, item uint32, count uint32) ([]string, error) {
	setup, err := setupName("additem", bot)
	if err != nil {
		return nil, err
	}
	if item == 0 {
		return nil, fmt.Errorf("tbcmd: additem item id 0 is not an id")
	}
	if count == 0 {
		count = 1
	}
	line := ".tb additem " + setup + " " + strconv.FormatUint(uint64(item), 10)
	if count != 1 {
		line += " " + strconv.FormatUint(uint64(count), 10)
	}
	raws, rep, err := c.freeTextNamed(ctx, line, bot)
	if err != nil {
		return raws, err
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return raws, &TestkitRefused{Cmd: "additem", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return raws, &TestkitRefused{Cmd: "additem", Text: joined}
	}
	return raws, nil
}

// RemoveItemResult is the module's `removeitem` answer: the item id, how many
// units it took out of the bags, and how many of the item the bags still hold
// afterwards (the module's own read-back, never a computed number).
type RemoveItemResult struct {
	Bot     string
	Item    uint32
	Removed int
	Left    int
}

// RemoveItemByID sends `.tb removeitem <character> <item id> [count]`, the
// module's removal form (TB-COMMANDS.md: `.tb removeitem [<character>] <item
// id> [count]`). It destroys up to count units of that item from the
// character's BAGS (never a worn piece, the bank or a keyring slot) and
// answers `removeitem bot=<name> item=<id> removed=<n> left=<n>`; count 0
// means the module's "all of it". The answer must name the asked character
// and item; it is not the proof, the caller reads the carried count back.
func (c *Client) RemoveItemByID(ctx context.Context, character string, item uint32, count uint32) (RemoveItemResult, []string, error) {
	setup, err := setupName("removeitem", character)
	if err != nil {
		return RemoveItemResult{}, nil, err
	}
	if item == 0 {
		return RemoveItemResult{}, nil, fmt.Errorf("tbcmd: removeitem item id 0 is not an id")
	}
	line := ".tb removeitem " + setup + " " + strconv.FormatUint(uint64(item), 10)
	if count > 0 {
		line += " " + strconv.FormatUint(uint64(count), 10)
	}
	raws, rep, err := c.freeTextNamed(ctx, line, character)
	if err != nil {
		return RemoveItemResult{}, raws, err
	}
	if res, ok, perr := parseRemoveItem(raws); ok {
		if perr != nil {
			return RemoveItemResult{}, raws, perr
		}
		if !strings.EqualFold(res.Bot, setup) || res.Item != item {
			return res, raws, fmt.Errorf("%w: removeitem answered for %q item %d, asked for %q item %d",
				ErrBadReport, res.Bot, res.Item, setup, item)
		}
		return res, raws, nil
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return RemoveItemResult{}, raws, &TestkitRefused{Cmd: "removeitem", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return RemoveItemResult{}, raws, &TestkitRefused{Cmd: "removeitem", Text: joined}
	}
	return RemoveItemResult{}, raws, fmt.Errorf("%w: .tb %s: no removeitem record in the answer", ErrBadReport, line)
}

// ErrRemoveItemInstanceUnsupported reports a module whose `.tb removeitem` has
// no guid form: the server read the word "guid" as the item id and answered
// its typed error record, or the command itself is unknown (a usage line or
// "unknown command"), so the module predates the instance form. A caller falls
// back to the id form and must not claim a teardown proved.
var ErrRemoveItemInstanceUnsupported = errors.New("tbcmd: .tb removeitem guid is not supported by the module")

// RemoveInstanceResult is the module's `removeitem guid` answer: the instance
// it destroyed, the item it was, how many units went with it, how many the
// character still carries and where the instance lay (worn or bags).
type RemoveInstanceResult struct {
	Bot     string
	GUID    string // the module's low-part form
	Item    uint32
	Removed int
	Left    int
	HasLeft bool
	From    string // worn, bags; empty when the module named neither
}

// RemoveItemInstance sends `.tb removeitem <character> guid <item guid>`, the
// module's instance form (TB-COMMANDS.md): it destroys that one instance
// wherever it lies, worn or in the bags, so the bot's own re-equip poll has no
// window to undo the unequip (the id form removes from the bags only, and a
// piece it just unequipped is put straight back on by the bot's AI). It
// answers `removeitem bot=<name> guid=<low part> item=<id> removed=<n>
// [left=<n>] [from=<worn|bags>]`. The answer must name the asked character and
// instance; it is not the proof, the caller reads the carried count and the
// gear back. A module without the form answers its typed error record
// (`error code=bad-id cmd=removeitem msg=guid`), the id form's usage line or
// "unknown command": that is ErrRemoveItemInstanceUnsupported, never a
// removal.
func (c *Client) RemoveItemInstance(ctx context.Context, character, guid string) (RemoveInstanceResult, []string, error) {
	setup, err := setupName("removeitem", character)
	if err != nil {
		return RemoveInstanceResult{}, nil, err
	}
	want, err := ItemInstanceGUID(guid)
	if err != nil {
		return RemoveInstanceResult{}, nil, fmt.Errorf("tbcmd: removeitem: %w", err)
	}
	line := ".tb removeitem " + setup + " guid " + want
	// The unfiltered answer: a module without the instance form refuses the
	// command itself (its typed error record, or "usage: .tb removeitem
	// <character> <item id> [count]"), and that line names no character, so a
	// subject filter would drop the one line this call has to read.
	raws, rep, err := c.freeTextLines(ctx, line)
	if err != nil {
		text := err.Error() + "\n" + strings.Join(raws, "\n")
		if removeItemGuidUnsupported(text) {
			return RemoveInstanceResult{}, raws, fmt.Errorf("%w: %s", ErrRemoveItemInstanceUnsupported, text)
		}
		if strings.Contains(strings.ToLower(text), "no-such-item") {
			return RemoveInstanceResult{}, raws, &TestkitRefused{Cmd: "removeitem", Text: text}
		}
		return RemoveInstanceResult{}, raws, err
	}
	joined := removeItemLines(raws)
	if res, ok, perr := parseRemoveItemInstance(raws); ok {
		if perr != nil {
			return RemoveInstanceResult{}, raws, perr
		}
		got, gerr := ItemInstanceGUID(res.GUID)
		if !strings.EqualFold(res.Bot, setup) || gerr != nil || got != want {
			return res, raws, fmt.Errorf("%w: removeitem guid answered for %q guid %q, asked for %q guid %s",
				ErrBadReport, res.Bot, res.GUID, setup, want)
		}
		return res, raws, nil
	}
	if removeItemGuidUnsupported(joined) {
		return RemoveInstanceResult{}, raws, fmt.Errorf("%w: %s", ErrRemoveItemInstanceUnsupported, joined)
	}
	if strings.Contains(strings.ToLower(joined), "no-such-item") {
		// The module does not hold the instance: a refusal the caller reads as
		// "there is nothing left to destroy", never as a transport failure.
		return RemoveInstanceResult{}, raws, &TestkitRefused{Cmd: "removeitem", Text: joined}
	}
	if rep != nil && rep.Refusal != nil {
		return RemoveInstanceResult{}, raws, &TestkitRefused{Cmd: "removeitem", Text: firstNonEmpty(namedOnly(raws, character), rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return RemoveInstanceResult{}, raws, &TestkitRefused{Cmd: "removeitem", Text: joined}
	}
	return RemoveInstanceResult{}, raws, fmt.Errorf("%w: .tb %s: no removeitem record in the answer", ErrBadReport, line)
}

// removeItemLines keeps the answer lines that can be this command's: a
// removeitem record, the module's typed error record for it, a usage line, an
// unknown-command answer, or the module's own refusal (which names the removal
// or a missing instance).
func removeItemLines(raws []string) string {
	var keep []string
	for _, l := range raws {
		low := strings.ToLower(l)
		if strings.Contains(low, "removeitem") || strings.Contains(low, "unknown command") ||
			strings.Contains(low, "no-such-item") || strings.Contains(low, "removal") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// removeItemGuidUnsupported reports a module that does not know the guid form:
// it read "guid" as an item id and answered its typed error record (`error
// code=bad-id cmd=removeitem msg=guid`; ParseId fails on the word), or it does
// not know the command (the id form's usage line or an unknown-command
// answer). The word-level match is the same kind the refusal matcher uses.
func removeItemGuidUnsupported(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "usage:") || strings.Contains(lower, "unknown command") {
		return true
	}
	return strings.Contains(lower, "code=bad-id") && strings.Contains(lower, "cmd=removeitem") &&
		strings.Contains(lower, "msg=guid")
}

// parseRemoveItemInstance finds the module's `removeitem bot= guid= item=
// removed=` record. ok is false when no line starts with the record word; err
// is set when the record is there but a key is missing or not a number. left=
// and from= are the module's read-back and are kept when present.
func parseRemoveItemInstance(raws []string) (RemoveInstanceResult, bool, error) {
	for _, raw := range raws {
		fields := strings.Fields(raw)
		at := -1
		for i, f := range fields {
			if f == "removeitem" {
				at = i
				break
			}
		}
		if at < 0 {
			continue
		}
		kv := map[string]string{}
		for _, f := range fields[at+1:] {
			if strings.HasPrefix(f, "#") {
				continue
			}
			if k, v, found := strings.Cut(f, "="); found {
				kv[k] = v
			}
		}
		if _, has := kv["guid"]; !has {
			continue // the id form's record, not this call's answer
		}
		var res RemoveInstanceResult
		res.Bot, res.GUID, res.From = kv["bot"], kv["guid"], kv["from"]
		item, ierr := strconv.ParseUint(kv["item"], 10, 32)
		removed, rerr := strconv.Atoi(kv["removed"])
		if res.Bot == "" || res.GUID == "" || ierr != nil || item == 0 || rerr != nil || removed < 0 {
			return res, true, fmt.Errorf("%w: removeitem guid record needs bot=, guid=, item= and removed= (0 or more): %q", ErrBadReport, raw)
		}
		res.Item, res.Removed = uint32(item), removed
		if v, has := kv["left"]; has {
			left, lerr := strconv.Atoi(v)
			if lerr != nil || left < 0 {
				return res, true, fmt.Errorf("%w: removeitem left= is not a count: %q", ErrBadReport, raw)
			}
			res.Left, res.HasLeft = left, true
		}
		return res, true, nil
	}
	return RemoveInstanceResult{}, false, nil
}

// parseRemoveItem finds the `removeitem bot= item= removed= left=` line. ok is
// false when no line starts with the record word; err is set when the record
// is there but a key is missing or not a number.
func parseRemoveItem(raws []string) (RemoveItemResult, bool, error) {
	for _, raw := range raws {
		fields := strings.Fields(raw)
		at := -1
		for i, f := range fields {
			if f == "removeitem" {
				at = i
				break
			}
		}
		if at < 0 {
			continue
		}
		kv := map[string]string{}
		for _, f := range fields[at+1:] {
			if strings.HasPrefix(f, "#") {
				continue
			}
			if k, v, found := strings.Cut(f, "="); found {
				kv[k] = v
			}
		}
		var res RemoveItemResult
		res.Bot = kv["bot"]
		item, ierr := strconv.ParseUint(kv["item"], 10, 32)
		removed, rerr := strconv.Atoi(kv["removed"])
		left, lerr := strconv.Atoi(kv["left"])
		if res.Bot == "" || ierr != nil || rerr != nil || lerr != nil || removed < 0 || left < 0 {
			return res, true, fmt.Errorf("%w: removeitem record needs bot=, item=, removed= (0 or more), left=: %q", ErrBadReport, raw)
		}
		res.Item, res.Removed, res.Left = uint32(item), removed, left
		return res, true, nil
	}
	return RemoveItemResult{}, false, nil
}

// firstNonEmpty prefers the raw lines the server sent; the collector's
// refusal text is the fallback when the run ended another way.
func firstNonEmpty(raws []string, fallback string) string {
	if joined := strings.Join(raws, "\n"); strings.TrimSpace(joined) != "" {
		return joined
	}
	return fallback
}

// AddItemResult is the module's own account of one `.tb additem`: the item
// instances that give created, each as the module names it (the GUID low
// part, see ItemInstanceGUID), on the character the answer names, and the
// carried count the answer read back. HasCreated is false when the answer
// carried no `created=` value at all: the module did not say which copies it
// made, so none of them may ever be treated as the trial's. An empty created=
// value is "this give made no instance of its own" (it merged into a stack the
// character already held).
type AddItemResult struct {
	Bot        string
	Item       uint32
	Count      int
	HasCount   bool
	Created    []string
	HasCreated bool
}

// addItemHuman is the module's own `.tb additem` answer (TbScripts.cpp: the
// carried count is the human line and the created instances are appended to
// it): `TortoiseBots: <name> now has <count> of item <entry>. created=<low
// part>[;<low part>...]`. An empty value means the store merged into a stack
// the character already had (nothing new was created).
var addItemHuman = regexp.MustCompile(`^TortoiseBots:\s+(\S+)\s+now has\s+(\d+)\s+of item\s+(\d+)\.\s+created=(\S*)$`)

// AddItemInstances sends `.tb additem <bot> <item id> [count]` and reads the
// module's own answer of what it created. Two shapes are accepted, both the
// module's own:
//
//	TortoiseBots: <name> now has <count> of item <entry>. created=<low[;low...]>
//	additem bot=<name> item=<entry> created=<low[;low...]>
//
// (the first is what the Forever module writes, the second the typed form its
// older builds and the test fakes use). The answer must name the asked
// character and item, and every created value must be an item instance the
// module names (a decimal GUID low part, or the 32-hex text); anything else is
// ErrBadReport. An answer without a created= value is not an error here
// (HasCreated false): the caller must record nothing for it. A "was not
// stored" answer is the module's refusal and never a record.
func (c *Client) AddItemInstances(ctx context.Context, bot string, item uint32, count uint32) (AddItemResult, []string, error) {
	setup, err := setupName("additem", bot)
	if err != nil {
		return AddItemResult{}, nil, err
	}
	if item == 0 {
		return AddItemResult{}, nil, fmt.Errorf("tbcmd: additem item id 0 is not an id")
	}
	if count == 0 {
		count = 1
	}
	line := ".tb additem " + setup + " " + strconv.FormatUint(uint64(item), 10)
	if count != 1 {
		line += " " + strconv.FormatUint(uint64(count), 10)
	}
	raws, rep, err := c.freeTextNamed(ctx, line, bot)
	if err != nil {
		return AddItemResult{}, raws, err
	}
	// The record is read before the refusal words: a GUID is hex and can
	// spell one ("dead"). A give the module did not store is not a record,
	// though: its line carries the refusal and still appends created= (empty).
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return AddItemResult{}, raws, &TestkitRefused{Cmd: "additem", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	res, ok, perr := parseAddItem(raws)
	if ok {
		if perr != nil {
			return AddItemResult{}, raws, perr
		}
		if looksLikeNotStored(joined) {
			return AddItemResult{}, raws, &TestkitRefused{Cmd: "additem", Text: joined}
		}
		if !strings.EqualFold(res.Bot, setup) || res.Item != item {
			return AddItemResult{}, raws, fmt.Errorf("%w: additem answered for %q item %d, asked for %q item %d",
				ErrBadReport, res.Bot, res.Item, setup, item)
		}
		return res, raws, nil
	}
	if looksLikeRefusal(joined) {
		return AddItemResult{}, raws, &TestkitRefused{Cmd: "additem", Text: joined}
	}
	return AddItemResult{}, raws, nil
}

// looksLikeNotStored reports the module's own refusal of a give it could not
// store ("the item was not stored (bags full?). created="). Its line still
// appends created=, so it must be refused before the record is trusted.
func looksLikeNotStored(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "was not stored") || strings.Contains(lower, "bags full")
}

// ParseAddItemAnswer reads the module's own `.tb additem` answer lines (the
// shapes AddItemInstances accepts). A caller that kept the answer — the
// bench's ledger keeps the give's reply — can record what a give created even
// when the journal write or the answer's read at give time did not.
func ParseAddItemAnswer(raws []string) (AddItemResult, bool, error) {
	return parseAddItem(raws)
}

// parseAddItem finds the module's answer record. ok is false when no line
// carries a created= value; err is set when the record is there but malformed.
func parseAddItem(raws []string) (AddItemResult, bool, error) {
	for _, raw := range raws {
		line := strings.TrimSpace(raw)
		if m := addItemHuman.FindStringSubmatch(line); m != nil {
			var res AddItemResult
			res.Bot = m[1]
			count, cerr := strconv.Atoi(m[2])
			id, ierr := strconv.ParseUint(m[3], 10, 32)
			if cerr != nil || ierr != nil || id == 0 {
				return res, true, fmt.Errorf("%w: additem answer needs a count and an item: %q", ErrBadReport, raw)
			}
			res.Item, res.Count, res.HasCount = uint32(id), count, true
			res.HasCreated = true
			seen := map[string]bool{}
			for _, part := range strings.Split(m[4], ";") {
				if strings.TrimSpace(part) == "" {
					continue
				}
				g, gerr := ItemInstanceGUID(part)
				if gerr != nil {
					return AddItemResult{}, true, fmt.Errorf("%w: additem created= value: %v", ErrBadReport, gerr)
				}
				if !seen[g] {
					seen[g] = true
					res.Created = append(res.Created, g)
				}
			}
			return res, true, nil
		}
	}
	for _, raw := range raws {
		fields := strings.Fields(raw)
		at := -1
		for i, f := range fields {
			if f == "additem" {
				at = i
				break
			}
		}
		if at < 0 {
			continue
		}
		kv := map[string]string{}
		for _, f := range fields[at+1:] {
			if strings.HasPrefix(f, "#") {
				continue
			}
			if k, v, found := strings.Cut(f, "="); found {
				kv[k] = v
			}
		}
		created, has := kv["created"]
		if !has {
			continue
		}
		var res AddItemResult
		res.Bot = kv["bot"]
		id, ierr := strconv.ParseUint(kv["item"], 10, 32)
		if res.Bot == "" || ierr != nil || id == 0 {
			return res, true, fmt.Errorf("%w: additem record needs bot= and item=: %q", ErrBadReport, raw)
		}
		res.Item = uint32(id)
		if n, nerr := strconv.Atoi(kv["inv"]); nerr == nil {
			res.Count, res.HasCount = n, true
		}
		res.HasCreated = true
		seen := map[string]bool{}
		for _, part := range strings.Split(created, ";") {
			if strings.TrimSpace(part) == "" {
				continue
			}
			g, gerr := ItemInstanceGUID(part)
			if gerr != nil {
				return AddItemResult{}, true, fmt.Errorf("%w: additem created= value: %v", ErrBadReport, gerr)
			}
			if !seen[g] {
				seen[g] = true
				res.Created = append(res.Created, g)
			}
		}
		return res, true, nil
	}
	return AddItemResult{}, false, nil
}

// UnequipResult is the module's answer to an instance-checked unequip: the
// instance it acted on, the item it is, the module's own result word, and
// where the copy landed when it moved.
type UnequipResult struct {
	Bot    string
	GUID   string
	Item   uint32
	Result string // "unequipped" or "refused"
	Why    string // the module's refusal reason, "" on a move
	Bag    int
	Slot   int
	HasPos bool
}

// Moved reports whether the module put the instance into the bags.
func (u UnequipResult) Moved() bool { return u.Result == "unequipped" }

// UnequipItemInstance sends `.tb unequip <character> guid <item guid>`: the
// module moves the one worn copy the GUID names into the bags, checking at
// the moment of the move that the equipment slot still holds that very
// instance, and answers
// `unequip bot=<name> guid=<low part> item=<id> result=<unequipped|refused>
// why=<empty|no-such-item|not-worn|bags-full|EQUIP_ERR_...> [bag= slot=]`
// (TB-COMMANDS.md). The GUID is the module's low-part form (or 32-hex text),
// never a slot: a slot can hold a different copy of the same item by the time
// the command lands. A refusal is a record, not a transport error; the caller
// decides what "not-worn" means for it.
func (c *Client) UnequipItemInstance(ctx context.Context, bot, guid string) (UnequipResult, []string, error) {
	setup, err := setupName("unequip", bot)
	if err != nil {
		return UnequipResult{}, nil, err
	}
	want, err := ItemInstanceGUID(guid)
	if err != nil {
		return UnequipResult{}, nil, fmt.Errorf("tbcmd: unequip: %w", err)
	}
	line := ".tb unequip " + setup + " guid " + want
	raws, rep, err := c.freeTextNamed(ctx, line, bot)
	if err != nil {
		return UnequipResult{}, raws, err
	}
	if res, ok, perr := parseUnequip(raws); ok {
		if perr != nil {
			return UnequipResult{}, raws, perr
		}
		got, gerr := ItemInstanceGUID(res.GUID)
		if !strings.EqualFold(res.Bot, setup) || gerr != nil || got != want {
			return res, raws, fmt.Errorf("%w: unequip answered for %q guid %q, asked for %q guid %s",
				ErrBadReport, res.Bot, res.GUID, setup, want)
		}
		return res, raws, nil
	}
	joined := strings.Join(raws, "\n")
	if rep != nil && rep.Refusal != nil {
		return UnequipResult{}, raws, &TestkitRefused{Cmd: "unequip", Text: firstNonEmpty(raws, rep.RefusalText)}
	}
	if looksLikeRefusal(joined) {
		return UnequipResult{}, raws, &TestkitRefused{Cmd: "unequip", Text: joined}
	}
	return UnequipResult{}, raws, fmt.Errorf("%w: .tb %s: no unequip record in the answer", ErrBadReport, line)
}

// parseUnequip finds the module's one `unequip bot= guid= result= ...` record.
func parseUnequip(raws []string) (UnequipResult, bool, error) {
	for _, raw := range raws {
		fields := strings.Fields(raw)
		at := -1
		for i, f := range fields {
			if f == "unequip" {
				at = i
				break
			}
		}
		if at < 0 {
			continue
		}
		kv := map[string]string{}
		for _, f := range fields[at+1:] {
			if strings.HasPrefix(f, "#") {
				continue
			}
			if k, v, found := strings.Cut(f, "="); found {
				kv[k] = v
			}
		}
		res := UnequipResult{Bot: kv["bot"], GUID: kv["guid"], Result: kv["result"], Why: kv["why"], Bag: -1, Slot: -1}
		if res.Bot == "" || res.GUID == "" || (res.Result != "unequipped" && res.Result != "refused") {
			return res, true, fmt.Errorf("%w: unequip record needs bot=, guid= and result=<unequipped|refused>: %q", ErrBadReport, raw)
		}
		if v, has := kv["item"]; has {
			item, ierr := strconv.ParseUint(v, 10, 32)
			if ierr != nil || item == 0 {
				return res, true, fmt.Errorf("%w: unequip item= is not an id: %q", ErrBadReport, raw)
			}
			res.Item = uint32(item)
		}
		if v, has := kv["bag"]; has {
			bag, berr := strconv.Atoi(v)
			if berr != nil || bag < 0 {
				return res, true, fmt.Errorf("%w: unequip bag= is not a number: %q", ErrBadReport, raw)
			}
			res.Bag = bag
		}
		if v, has := kv["slot"]; has {
			slot, serr := strconv.Atoi(v)
			if serr != nil || slot < 0 {
				return res, true, fmt.Errorf("%w: unequip slot= is not a number: %q", ErrBadReport, raw)
			}
			res.Slot = slot
		}
		res.HasPos = res.Bag >= 0 && res.Slot >= 0
		return res, true, nil
	}
	return UnequipResult{}, false, nil
}
