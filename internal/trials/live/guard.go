package live

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The closed template set of gm_guard.py for ForeverCore, rendered here
// instead of raw text: levelup learn unaura aura damage modify_hp
// modify_mana modify_rage modify_energy npc_add_temp go_xyz additem cooldown
// die revive gm_off gm_visible_on lookup_item combatstop. `.tb` lines go through TBM only
// (the hires' items are the test kit's commands); additem is the one item a
// player may be given, and only on the bench's own character (playergear.go
// gives a kit piece when the character carries none of it); revive raises that
// same character when the previous trial left it dead (`.revive` with no name
// revives the sender, cs_misc.cpp HandleReviveCommand); combatstop ends the
// fight of one named character the bench owns: a hire or extra in the trial's
// scope, or the session's own character (`.combatstop <name>`,
// cs_misc.cpp HandleCombatStopCommand, CombatStop on that player only).
// There is one `gm` call site in this package (Guard.Send); the test
// TestGuardOneCallSite greps for it.
var guardTemplates = map[string]string{
	"combatstop":    ".combatstop {0}",
	"levelup":       ".levelup {0}",
	"learn":         ".learn {0}",
	"unaura":        ".unaura {0}",
	"aura":          ".aura {0}",
	"damage":        ".damage {0}",
	"modify_hp":     ".modify hp {0} {1}",
	"modify_mana":   ".modify mana {0} {1}",
	"modify_rage":   ".modify rage {0} {1}",
	"modify_energy": ".modify energy {0} {1}",
	"npc_add_temp":  ".npc add temp {0}",
	"go_xyz":        ".go xyz {0} {1} {2} {3}",
	"additem":       ".additem {0} {1}",
	"cooldown":      ".cooldown",
	"die":           ".die",
	"revive":        ".revive",
	"gm_off":        ".gm off",
	"gm_visible_on": ".gm visible on",
	"lookup_item":   ".lookup item {0}",
}

// guardClassifiers is the CLASSIFY table: raw text is refused unless it
// matches one of these whole-line patterns.
var guardClassifiers = []struct {
	re   *regexp.Regexp
	kind string
}{
	{regexp.MustCompile(`\.gm visible on`), "gm_visible_on"},
	{regexp.MustCompile(`\.gm off`), "gm_off"},
	{regexp.MustCompile(`\.levelup (-?\d{1,2})`), "levelup"},
	{regexp.MustCompile(`\.learn (\d{1,6})`), "learn"},
	{regexp.MustCompile(`\.unaura (all|\d{1,6})`), "unaura"},
	{regexp.MustCompile(`\.aura (\d{1,6})`), "aura"},
	{regexp.MustCompile(`\.damage (\d{1,6})`), "damage"},
	{regexp.MustCompile(`\.modify hp (\d{1,6}) (\d{1,6})`), "modify_hp"},
	{regexp.MustCompile(`\.modify mana (\d{1,6}) (\d{1,6})`), "modify_mana"},
	{regexp.MustCompile(`\.modify rage (\d{1,3}) (\d{1,3})`), "modify_rage"},
	{regexp.MustCompile(`\.modify energy (\d{1,3}) (\d{1,3})`), "modify_energy"},
	{regexp.MustCompile(`\.npc add temp (\d{1,6})`), "npc_add_temp"},
	{regexp.MustCompile(`\.go xyz (-?\d{1,6}) (-?\d{1,6}) (-?\d{1,6})(?: (\d{1,2}))?`), "go_xyz"},
	{regexp.MustCompile(`\.additem (\d{1,6}) (\d{1,2})`), "additem"},
	{regexp.MustCompile(`\.cooldown`), "cooldown"},
	{regexp.MustCompile(`\.die`), "die"},
	{regexp.MustCompile(`\.revive`), "revive"},
	{regexp.MustCompile(`\.combatstop ([A-Za-z]{2,12})`), "combatstop"},
	{regexp.MustCompile(`\.lookup item ([A-Za-z0-9 ':.\-]{1,60})`), "lookup_item"},
}

// guardTargets bounds each kind to a target class, as TARGETS does.
var guardTargets = map[string][]string{
	"combatstop":    {"self", "hire"},
	"gm_visible_on": {"none", "self"},
	"gm_off":        {"none", "self"},
	"levelup":       {"self"},
	"learn":         {"self"},
	"unaura":        {"self", "hire"},
	"aura":          {"self", "hire"},
	"damage":        {"self"},
	"modify_hp":     {"self", "hire"},
	"modify_mana":   {"hire"},
	"modify_rage":   {"hire"},
	"modify_energy": {"hire"},
	"npc_add_temp":  {"none"},
	"go_xyz":        {"none", "self"},
	"additem":       {"self"},
	"cooldown":      {"self", "hire"},
	"die":           {"summon"},
	"revive":        {"self"},
	"lookup_item":   {"none"},
}

// GmRefused is raw text outside the closed set: never sent.
type GmRefused struct{ Text string }

func (e *GmRefused) Error() string {
	return fmt.Sprintf("gm refused (outside the closed set): %q", e.Text)
}

// guardArgCounts is the closed template arity: Send rejects extra args, and
// SendText's re-extracted groups must match it, so unfilled {n} slots and
// trailing text can never reach the server.
var guardArgCounts = map[string]int{
	"levelup": 1, "learn": 1, "unaura": 1, "aura": 1, "damage": 1,
	"modify_hp": 2, "modify_mana": 2, "modify_rage": 2, "modify_energy": 2,
	"npc_add_temp": 1, "go_xyz": 4, "additem": 2, "cooldown": 0, "die": 0, "revive": 0,
	"gm_off": 0, "gm_visible_on": 0, "lookup_item": 1, "combatstop": 1,
}

// ClassifyGuard names the template kind of raw text, or "" when no template
// matches it whole. The match is on the single line with no surrounding
// whitespace or control characters: leading/trailing newlines never pass.
func ClassifyGuard(text string) string {
	if text == "" || strings.TrimSpace(text) != text || strings.ContainsAny(text, "\r\n\x00") {
		return ""
	}
	for _, c := range guardClassifiers {
		m := c.re.FindStringSubmatch(text)
		if len(m) == 0 {
			continue
		}
		if m[0] == text {
			return c.kind
		}
	}
	return ""
}

// GuardTarget is one send target class: who the line may act on.
type GuardTarget string

const (
	TargetNone   GuardTarget = "none"
	TargetSelf   GuardTarget = "self"
	TargetHire   GuardTarget = "hire"
	TargetSummon GuardTarget = "summon"
	// TargetFight is a creature the bench proved to be fighting a bench
	// character (a world mob that wandered into the arena). Only the fight
	// end's hands accept it (evade, and the kill that removes the cause of a
	// fight); every other hand refuses it.
	TargetFight GuardTarget = "fight"
)

// Guard is the only path for GM text: Send renders a closed template after
// checking the target class, and SendText classifies raw text against the
// same closed set and refuses anything else.
type Guard struct {
	client     *Client
	playerGUID string
	ledger     *Ledger
	marks      *Marks
	onGM       func(kind, text, target string)
	dryRun     bool
	aborted    func() string

	// hire, extras and summons are the rest of the trial's unit scope: the
	// guids the serve's GM-unit allowlist must hold before a hand acts.
	hire      string
	extras    []string
	bench     []string
	fight     []string
	summons   func() []string
	logf      func(format string, args ...any)
	mu        sync.Mutex
	lastUnit  string
	lastFight string
}

// GuardOptions carries the ledger, the marks file (for the gm rows), the
// player's guid (the "self" target), and the dry-run/abort switches.
type GuardOptions struct {
	Ledger     *Ledger
	Marks      *Marks
	PlayerGUID string
	HireGUID   string
	ExtraGUIDs []string
	// Summons reports the guids this repeat summoned so far (the ledger's
	// own rows); a hand on a summon must find it there first.
	Summons func() []string
	DryRun  bool
	Abort   func() string
	OnGM    func(kind, text, target string)
	// Log receives the named line of every fight cause the bench removes
	// (fightcause.go); nil logs nothing.
	Log func(format string, args ...any)
}

// AbortReason reports the runner's abort reason ("", while the run holds
// its lease): the aborted callback the runner wires from Hold.RenewErr.
func (g *Guard) AbortReason() string {
	if fn := g.abortFn(); fn != nil {
		return fn()
	}
	return ""
}

// NewGuard returns the runner's GM guard over client.
func NewGuard(client *Client, opts GuardOptions) *Guard {
	g := &Guard{client: client, ledger: opts.Ledger, marks: opts.Marks,
		playerGUID: normGUIDOf(opts.PlayerGUID), dryRun: opts.DryRun,
		aborted: opts.Abort, onGM: opts.OnGM, hire: normGUIDOf(opts.HireGUID),
		summons: opts.Summons, logf: opts.Log}
	for _, e := range opts.ExtraGUIDs {
		if v := normGUIDOf(e); v != "" {
			g.extras = append(g.extras, v)
		}
	}
	return g
}

// abortFn reads the abort check under the mutex (teardown swaps it).
func (g *Guard) abortFn() func() string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.aborted
}

// PlayerGUID is the session's own character (the "self" target).
func (g *Guard) PlayerGUID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.playerGUID
}

// SetAbort replaces the abort check: teardown swaps in its own (a lost lease
// still stops it, a Ctrl-C does not).
func (g *Guard) SetAbort(fn func() string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.aborted = fn
}

// SetHire sets the hire guid once the setup knows it (the guard is built
// before provisioning).
func (g *Guard) SetHire(guid string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hire = normGUIDOf(guid)
}

// SetExtras replaces the extra bots' guids once the setup knows them, so a
// line that acts on an extra (combatstop ends its fight) finds it in the
// trial's scope. An empty guid is dropped.
func (g *Guard) SetExtras(guids []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.extras = nil
	for _, e := range guids {
		if v := normGUIDOf(e); v != "" {
			g.extras = append(g.extras, v)
		}
	}
}

// AddBench names one of the bench's own characters for the fight end only. The
// setup and the teardown provision the hires before the run learns its hire and
// extra guids, so `.combatstop <name>` on one of them is only possible once the
// provisioner names it here. The character joins the unit scope the serve is
// told (trial_units) and is accepted as the hire-class target of combatstop and
// of nothing else: every other hand still needs the hire or an extra the run
// named, so naming a bench character never widens what a hand may do. The
// provisioner handles bench characters only (OnBench). An empty guid, the
// session's own character and a guid already in scope change nothing.
func (g *Guard) AddBench(guid string) {
	v := normGUIDOf(guid)
	if v == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if v == g.playerGUID || v == g.hire {
		return
	}
	for _, e := range g.extras {
		if e == v {
			return
		}
	}
	for _, e := range g.bench {
		if e == v {
			return
		}
	}
	g.bench = append(g.bench, v)
}

// BenchGUIDs is every guid the bench owns in this guard's scope: the session's
// own character, the hire, the extras and the characters named through
// AddBench. The trial's summons are not in it.
func (g *Guard) BenchGUIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	add := func(v string) {
		if v == "" {
			return
		}
		for _, e := range out {
			if e == v {
				return
			}
		}
		out = append(out, v)
	}
	add(g.playerGUID)
	add(g.hire)
	for _, e := range g.extras {
		add(e)
	}
	for _, e := range g.bench {
		add(e)
	}
	return out
}

// Logf writes one line to the runner's log, when one is wired.
func (g *Guard) Logf(format string, args ...any) {
	if g != nil && g.logf != nil {
		g.logf(format, args...)
	}
}

// isBench reports whether guid was named through AddBench.
func (g *Guard) isBench(guid string) bool {
	v := normGUIDOf(guid)
	if v == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, e := range g.bench {
		if e == v {
			return true
		}
	}
	return false
}

// AddFightCreature names a creature the trial teardown proved to be fighting a
// bench character, so the fight end may make it leave combat. The creature is
// not a trial unit: it is only in the GM-unit allowlist the serve is told, and
// only the fight end's gm_evade accepts this class (where returns TargetFight
// for it, which no other hand asks for). An empty guid, a guid already named
// and any guid in the trial's own scope change nothing.
func (g *Guard) AddFightCreature(guid string) {
	v := normGUIDOf(guid)
	if v == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if v == g.playerGUID || v == g.hire {
		return
	}
	for _, e := range g.extras {
		if e == v {
			return
		}
	}
	for _, e := range g.bench {
		if e == v {
			return
		}
	}
	for _, e := range g.fight {
		if e == v {
			return
		}
	}
	g.fight = append(g.fight, v)
}

// isFight reports whether guid was named through AddFightCreature.
func (g *Guard) isFight(guid string) bool {
	v := normGUIDOf(guid)
	if v == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.isFightLocked(v)
}

// isFight reports whether guid was named through AddFightCreature. The caller
// holds the mutex.
func (g *Guard) isFightLocked(guid string) bool {
	for _, e := range g.fight {
		if e == guid {
			return true
		}
	}
	return false
}

// normGUIDOf is the one guid normaliser of the bench: see canonGUID.
func normGUIDOf(s string) string { return canonGUID(s) }

// allowedTarget reports whether kind may act on targetClass for target guid.
func (g *Guard) allowedTarget(kind string, class GuardTarget, target string) bool {
	want, ok := guardTargets[kind]
	if !ok {
		return false
	}
	hit := false
	for _, w := range want {
		if w == string(class) {
			hit = true
		}
	}
	if !hit {
		return false
	}
	tg := normGUIDOf(target)
	if tg == "" && (class == TargetSelf || class == TargetHire || class == TargetSummon) {
		return false
	}
	if class == TargetSelf && g.playerGUID != "" && tg != g.playerGUID {
		return false
	}
	// A hire or summon target must be one of this trial's own units: the
	// serve's trial_units allowlist is the second barrier, not the only one.
	if (class == TargetHire || class == TargetSummon) && g.where(tg) != class {
		// A bench character named through AddBench is a hire-class target of
		// the fight end only.
		if !(kind == "combatstop" && class == TargetHire && g.isBench(tg)) {
			return false
		}
	}
	return true
}

// render fills a template's {0}..{n} slots.
func render(kind string, args []string) (string, error) {
	tmpl, ok := guardTemplates[kind]
	if !ok {
		return "", &GmRefused{Text: kind}
	}
	want, ok := guardArgCounts[kind]
	if !ok {
		return "", &GmRefused{Text: kind}
	}
	if len(args) != want {
		return "", &GmRefused{Text: kind + " (wrong arg count)"}
	}
	out := tmpl
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\r\n\x00{}") {
			return "", &GmRefused{Text: kind + " (bad arg)"}
		}
		out = strings.ReplaceAll(out, "{"+strconv.Itoa(i)+"}", a)
	}
	if strings.Contains(out, "{") || ClassifyGuard(out) != kind {
		return "", &GmRefused{Text: kind + " (not in the closed set)"}
	}
	return out, nil
}

// selectionKinds are the raw lines the core reads off the selected unit, so
// the guard selects the target first (the old daemon's rule: the core
// applies a selection and a GM line on different threads). `.additem` is one
// of them: the core gives the item to getSelectedPlayerOrSelf()
// (cs_misc.cpp HandleAddItemCommand), so a hire left selected by an earlier
// line would take the player kit's piece.
var selectionKinds = map[string]bool{
	"damage": true, "modify_hp": true, "modify_mana": true, "modify_rage": true,
	"modify_energy": true, "aura": true, "unaura": true, "die": true,
	"levelup": true, "learn": true, "cooldown": true, "additem": true, "revive": true,
}

// unitLineKinds are the raw lines the serve's GM-unit boundary classifies:
// they must find their target on the trial_units allowlist.
var unitLineKinds = map[string]bool{
	"damage": true, "modify_hp": true, "modify_mana": true, "modify_rage": true,
	"modify_energy": true, "aura": true, "unaura": true, "die": true,
	"combatstop": true,
}

// scope is every guid this trial's GM hands may touch: the player, the hire,
// the extras and this repeat's summons.
func (g *Guard) scope() []string {
	g.mu.Lock()
	player, hire := g.playerGUID, g.hire
	extras := append(append([]string(nil), g.extras...), g.bench...)
	g.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = normGUIDOf(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(player)
	add(hire)
	for _, e := range extras {
		add(e)
	}
	if g.summons != nil {
		for _, v := range g.summons() {
			add(v)
		}
	}
	sort.Strings(out)
	return out
}

// ensureUnits registers the current unit scope with the serve (trial_units)
// when it changed since the last hand. A serve without --allow-gm-units
// answers -32006, which the caller reports: the hand never goes out blind.
func (g *Guard) ensureUnits(ctx context.Context) error {
	guids := g.scope()
	key := strings.Join(guids, ",")
	g.mu.Lock()
	same := key == g.lastUnit
	g.mu.Unlock()
	if same {
		return nil
	}
	if _, err := g.client.TrialUnits(ctx, guids); err != nil {
		return fmt.Errorf("trial_units: %w", err)
	}
	g.mu.Lock()
	g.lastUnit = key
	// A trial_units registration ends the serve's fight allowlist too, so the
	// next fight hand must register it again.
	g.lastFight = ""
	g.mu.Unlock()
	return nil
}

// fightScope is the fight-end allowlist: the creatures a teardown proved to be
// fighting a trial character. It is NOT part of the trial scope: those units
// reach the serve through fight_units, where only gm_evade accepts them, and
// the teardown clears the list when it is done.
func (g *Guard) fightScope() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.fight...)
}

// ensureFightUnits registers the fight allowlist with the serve (fight_units)
// when it changed. A serve without --allow-gm-units refuses it like
// trial_units, and the fight end then claims nothing.
func (g *Guard) ensureFightUnits(ctx context.Context) error {
	guids := g.fightScope()
	key := strings.Join(guids, ",")
	if key == "" {
		return nil
	}
	g.mu.Lock()
	same := key == g.lastFight
	g.mu.Unlock()
	if same {
		return nil
	}
	if _, err := g.client.FightUnits(ctx, guids); err != nil {
		return fmt.Errorf("fight_units: %w", err)
	}
	g.mu.Lock()
	g.lastFight = key
	g.mu.Unlock()
	return nil
}

// fightClearAttempt bounds one `fight_units` clear call. A fight end's own
// clear budget is 10 s, so two attempts of this bound always leave the retry a
// live context even when the first runs out its whole slice.
var fightClearAttempt = 5 * time.Second

// ClearFightCreatures empties the serve's fight allowlist: the fight end is
// done, so a creature it named is no longer reachable by any hand. On success
// the guard's own list is emptied too (a later line is refused on the Go side
// once the serve no longer accepts the guid). A failed clear is retried once,
// each attempt on its own bound; a clear that still fails leaves both lists as
// they are and is reported, so the caller logs it and a later clear can retry.
// A teardown that named nothing sends nothing, so a serve without the method
// is never asked for an empty list.
func (g *Guard) ClearFightCreatures(ctx context.Context) error {
	if len(g.fightScope()) == 0 {
		return nil
	}
	var err error
	for range 2 {
		actx, cancel := context.WithTimeout(ctx, fightClearAttempt)
		_, err = g.client.FightUnits(actx, nil)
		cancel()
		if err == nil {
			g.mu.Lock()
			g.fight = nil
			g.lastFight = ""
			g.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("fight_units clear: %w", err)
}

// selectUnit selects guid and waits up to 10 s for the server's echo in the
// character's target field.
func (g *Guard) selectUnit(ctx context.Context, guid string) error {
	want := normGUIDOf(guid)
	if want == "" {
		return &GmRefused{Text: "select: no guid"}
	}
	if err := g.client.Target(ctx, want); err != nil {
		return fmt.Errorf("target %s: %w", want, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := g.client.StatusOf(ctx)
		if err == nil && normGUIDOf(st.Target) == want {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("selection not confirmed for %s", want)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Send renders kind with args at target of class and sends it through the
// single `gm` call site of this package. A line the core reads off the
// selection selects its target first and proves the echo.
func (g *Guard) Send(ctx context.Context, kind string, class GuardTarget, target string, args ...string) error {
	line, err := render(kind, args)
	if err != nil {
		return err
	}
	if !g.allowedTarget(kind, class, target) {
		return &GmRefused{Text: line}
	}
	if fn := g.abortFn(); fn != nil && fn() != "" {
		return &Disconnected{err: fmt.Errorf("aborted: %s", fn())}
	}
	if !g.dryRun {
		if unitLineKinds[kind] {
			if err := g.ensureUnits(ctx); err != nil {
				return err
			}
		}
		if selectionKinds[kind] {
			if err := g.selectUnit(ctx, target); err != nil {
				return err
			}
		}
	}
	g.record(kind, line, target)
	if g.dryRun {
		return nil
	}
	err = g.client.GM(ctx, line) // the one gm call site in this package
	if kind == "learn" && IsAlreadyKnown(err) {
		// A rerun on the same character finds the spell learned already: the core answers with its error text
		// (cs_learn.cpp: LANG_YOU_KNOWN_SPELL). The goal of the line, the spell known, holds.
		if g.marks != nil {
			g.marks.Add(map[string]any{"kind": "gm_already_known", "kind_detail": kind, "target": targetOrNil(target)})
		}
		return nil
	}
	if IsNoReply(err) {
		// The line ran; this core prints nothing for it. The caller's
		// read-back proves the effect.
		if g.marks != nil {
			g.marks.Add(map[string]any{"kind": "gm_silent", "kind_detail": kind, "target": targetOrNil(target)})
		}
		return nil
	}
	return err
}

// record writes the marks and ledger rows of one GM action.
func (g *Guard) record(kind, line, target string) {
	if g.marks != nil {
		g.marks.Add(map[string]any{"kind": "gm", "line": line, "kind_detail": kind,
			"target": targetOrNil(target)})
	}
	if g.ledger != nil {
		g.ledger.Add(map[string]any{"kind": "gm", "line": line, "target": target})
	}
	if fn := g.onGM; fn != nil {
		fn(kind, line, target)
	}
}

// where reports the class a guid belongs to in this trial's scope, or "".
func (g *Guard) where(guid string) GuardTarget {
	v := normGUIDOf(guid)
	switch {
	case v == "":
		return ""
	case v == g.playerGUID:
		return TargetSelf
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if v == g.hire {
		return TargetHire
	}
	for _, e := range g.extras {
		if v == e {
			return TargetHire
		}
	}
	if g.summons != nil {
		for _, s := range g.summons() {
			if normGUIDOf(s) == v {
				return TargetSummon
			}
		}
	}
	if g.isFightLocked(v) {
		return TargetFight
	}
	return ""
}

// hand is the shared body of the typed GM hands: the abort check, the unit
// allowlist and the ledger row, then the one RPC.
func (g *Guard) hand(ctx context.Context, kind, guid string, want GuardTarget, call func() error) error {
	if fn := g.abortFn(); fn != nil && fn() != "" {
		return &Disconnected{err: fmt.Errorf("aborted: %s", fn())}
	}
	class := g.where(guid)
	if class == "" || class != want {
		return &GmRefused{Text: kind + " " + guid + " (outside this trial's scope)"}
	}
	if g.dryRun {
		g.record(kind, kind+" "+guid, guid)
		return nil
	}
	if err := g.ensureUnits(ctx); err != nil {
		return err
	}
	g.record(kind, kind+" "+guid, guid)
	err := call()
	if IsNoReply(err) {
		if g.marks != nil {
			g.marks.Add(map[string]any{"kind": "gm_silent", "kind_detail": kind, "target": guid})
		}
		return nil
	}
	return err
}

// Kill kills one ledgered summon through the serve's gm_kill hand. A guid the
// repeat did not summon is refused before anything is sent: that includes a
// creature the fight end named through AddFightCreature, because the bench
// never kills a world creature it did not summon.
func (g *Guard) Kill(ctx context.Context, guid string) error {
	return g.hand(ctx, "gm_kill", guid, TargetSummon, func() error {
		return g.client.GMKill(ctx, normGUIDOf(guid))
	})
}

// KillFightCreature ends a fight by removing its cause: it kills one creature
// that the fight end named through AddFightCreature (the serve's gm_kill hand,
// accepted for a fight_units guid). A guid not named is refused before anything
// is sent. Nothing else in the bench kills a creature that is not one of the
// trial's own summons.
func (g *Guard) KillFightCreature(ctx context.Context, guid string) error {
	const kind = "gm_kill"
	v := normGUIDOf(guid)
	if g.where(v) == TargetSummon {
		return g.Kill(ctx, v)
	}
	if !g.isFight(v) {
		return &GmRefused{Text: kind + " " + v + " (not a fight creature of this fight end)"}
	}
	return g.fightHandAs(ctx, kind, v, func() error { return g.client.GMKill(ctx, v) })
}

// EvadeFightCreature makes one creature a bench character is fighting leave
// combat, walk home and reset (the serve's gm_evade hand, `.npc evade`). Only
// a guid the teardown named through AddFightCreature is accepted, and only
// through the fight allowlist (fight_units): no other GM hand can reach it.
func (g *Guard) EvadeFightCreature(ctx context.Context, guid string) error {
	return g.fightHand(ctx, guid, func() error {
		return g.client.GMEvade(ctx, normGUIDOf(guid))
	})
}

// fightHand is the body of the fight end's evade hand: the abort check, the
// fight list, the fight allowlist registration, the ledger row, the call. It
// never uses the trial allowlist, so a fight creature can never be reached by
// another hand through a stale registration.
func (g *Guard) fightHand(ctx context.Context, guid string, call func() error) error {
	return g.fightHandAs(ctx, "gm_evade", guid, call)
}

// fightHandAs is fightHand for one named fight-end hand (gm_evade, gm_kill).
// It registers the trial's own scope first (trial_units), because the daemon
// proves a fight kill against it: a creature may be killed only while its own
// target is still a unit of this trial (serveGMKill).
func (g *Guard) fightHandAs(ctx context.Context, kind, guid string, call func() error) error {
	v := normGUIDOf(guid)
	if !g.isFight(v) {
		return &GmRefused{Text: kind + " " + v + " (not a fight creature of this teardown)"}
	}
	if fn := g.abortFn(); fn != nil && fn() != "" {
		return &Disconnected{err: fmt.Errorf("aborted: %s", fn())}
	}
	if g.dryRun {
		g.record(kind, kind+" "+v, v)
		return nil
	}
	if err := g.ensureUnits(ctx); err != nil {
		return err
	}
	if err := g.ensureFightUnits(ctx); err != nil {
		return err
	}
	g.record(kind, kind+" "+v, v)
	err := call()
	if IsNoReply(err) {
		if g.marks != nil {
			g.marks.Add(map[string]any{"kind": "gm_silent", "kind_detail": kind, "target": v})
		}
		return nil
	}
	return err
}

// SetHP sets one in-scope unit's health through gm_set_hp (the core sets
// current AND maximum health, so callers pass the unit's own maximum for a
// refill).
func (g *Guard) SetHP(ctx context.Context, guid string, hp int) error {
	class := g.where(guid)
	if class != TargetSelf && class != TargetHire {
		return &GmRefused{Text: "gm_set_hp " + guid + " (outside this trial's scope)"}
	}
	return g.hand(ctx, "gm_set_hp", guid, class, func() error {
		return g.client.GMSetHP(ctx, normGUIDOf(guid), hp)
	})
}

// SetCurrentHP sets one in-scope unit's current health through gm_set_hp's current-only form, leaving its maximum
// alone: the hand that makes a hurt unit without a hurt maximum.
func (g *Guard) SetCurrentHP(ctx context.Context, guid string, hp int) error {
	class := g.where(guid)
	if class != TargetSelf && class != TargetHire {
		return &GmRefused{Text: "gm_set_hp " + guid + " (outside this trial's scope)"}
	}
	return g.hand(ctx, "gm_set_hp", guid, class, func() error {
		return g.client.GMSetCurrentHP(ctx, normGUIDOf(guid), hp)
	})
}

// CombatLogWatch starts (unit, group) or stops (off) the core's GM combat-log watch. A start is held to the trial's
// own scope; off names no unit and is allowed anywhere.
func (g *Guard) CombatLogWatch(ctx context.Context, guid, mode string) error {
	switch mode {
	case "off":
		return g.handFree(ctx, "gm_combatlog", "gm_combatlog off", func() error {
			return g.client.GMCombatLog(ctx, "", mode)
		})
	case "unit", "group":
	default:
		return fmt.Errorf("gm_combatlog: mode must be unit, group or off")
	}
	class := g.where(guid)
	if class != TargetSelf && class != TargetHire {
		return &GmRefused{Text: "gm_combatlog " + guid + " (outside this trial's scope)"}
	}
	return g.hand(ctx, "gm_combatlog", guid, class, func() error {
		return g.client.GMCombatLog(ctx, normGUIDOf(guid), mode)
	})
}

// handFree is hand for a line that names no unit: the abort check and the ledger row, then the one RPC.
func (g *Guard) handFree(ctx context.Context, kind, line string, call func() error) error {
	if fn := g.abortFn(); fn != nil && fn() != "" {
		return &Disconnected{err: fmt.Errorf("aborted: %s", fn())}
	}
	if g.dryRun {
		g.record(kind, line, "")
		return nil
	}
	g.record(kind, line, "")
	err := call()
	if IsNoReply(err) {
		if g.marks != nil {
			g.marks.Add(map[string]any{"kind": "gm_silent", "kind_detail": kind})
		}
		return nil
	}
	return err
}

// RemoveAura strips one aura from an in-scope unit through gm_aura.
func (g *Guard) RemoveAura(ctx context.Context, guid string, spell int) error {
	class := g.where(guid)
	if class != TargetSelf && class != TargetHire {
		return &GmRefused{Text: "gm_aura " + guid + " (outside this trial's scope)"}
	}
	return g.hand(ctx, "gm_aura", guid, class, func() error {
		return g.client.GMAura(ctx, normGUIDOf(guid), spell, true)
	})
}

// botNameRe bounds a bot name that may appear in a module order line.
var botNameRe = regexp.MustCompile(`^[A-Za-z]{2,24}$`)

// CCOrder gives the hired bot the crowd-control assignment on the selected
// mob (`.bot cc moon <name>`, the module's own command that also sets the
// raid icon). The guard builds the line itself from a bot name, so no raw
// `.bot` text can be sent; the order is recorded like a GM line and obeys the
// run's abort.
func (g *Guard) CCOrder(ctx context.Context, bot string) (BotResult, error) {
	if !botNameRe.MatchString(bot) {
		return BotResult{}, &GmRefused{Text: "cc moon (bad bot name)"}
	}
	if fn := g.abortFn(); fn != nil && fn() != "" {
		return BotResult{}, &Disconnected{err: fmt.Errorf("aborted: %s", fn())}
	}
	line := ".bot cc moon " + bot
	g.record("cc_order", line, "")
	if g.dryRun {
		return BotResult{}, nil
	}
	return g.client.botLine(ctx, line, 10000, 0)
}

// SendText classifies raw text against the closed set and sends it only on a
// whole-line match; anything else is refused and never sent.
func (g *Guard) SendText(ctx context.Context, text string, class GuardTarget, target string) error {
	kind := ClassifyGuard(text)
	if kind == "" {
		return &GmRefused{Text: text}
	}
	return g.Send(ctx, kind, class, target, classifyArgs(text, kind)...)
}

// classifyArgs re-extracts the template args from raw text.
func classifyArgs(text, kind string) []string {
	if ClassifyGuard(text) == "" {
		return nil
	}
	for _, c := range guardClassifiers {
		if c.kind != kind {
			continue
		}
		if m := c.re.FindStringSubmatch(text); len(m) > 1 && m[0] == text {
			return m[1:]
		}
	}
	return nil
}

// targetOrNil stores a nil target for ledger rows without one.
func targetOrNil(target string) any {
	if normGUIDOf(target) == "" {
		return nil
	}
	return target
}
