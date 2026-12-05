package live

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// sampleUnitsYards is the units radius of one sampler tick (Python
// SAMPLE_UNITS_YARDS).
const sampleUnitsYards = 60

// disconnectSubs ends the repeat: the Python DISCONNECT pattern.
var disconnectSubs = []string{"disconnect", "logged out", "session lost", "session ended", "session closed", "left the world"}

// Guids is the setup.json guid table the collector samples: player, bot,
// pet, extras (up to 3) and mobs, plus marked for the normaliser.
type Guids struct {
	Player string
	Bot    string
	Pet    string
	Extras []string
	Mobs   []string
	Marked string
}

// GuidsOf reads the guids table of a setup.json doc.
func GuidsOf(setup map[string]any) Guids {
	var g Guids
	obj, _ := setup["guids"].(map[string]any)
	if obj == nil {
		return g
	}
	g.Player = canonGUIDAny(obj["player"])
	g.Bot = canonGUIDAny(obj["bot"])
	g.Pet = canonGUIDAny(obj["pet"])
	g.Marked = canonGUIDAny(obj["marked"])
	if list, ok := obj["extras"].([]any); ok {
		for _, e := range list {
			if s := canonGUIDAny(e); s != "" {
				g.Extras = append(g.Extras, s)
			}
		}
	}
	if len(g.Extras) > 3 {
		g.Extras = g.Extras[:3]
	}
	if list, ok := obj["mobs"].([]any); ok {
		for _, e := range list {
			if s := canonGUIDAny(e); s != "" {
				g.Mobs = append(g.Mobs, s)
			}
		}
	}
	return g
}

// Collector is one repeat's collectors: the event pump (events ≤ 900 ms
// wait, dedupe by seq, an events_dropped mark on ring drops) and the 1 Hz
// sampler with the exact keys of collect.py _rows. Together with the pump's
// ~1 call/s the sampler's status+units ticks stay at ≤ 4 calls/s.
type Collector struct {
	client  *Client
	repDir  string
	marks   *Marks
	guids   *Guids
	ledger  *Ledger
	rawPath string
	samples string

	mu        sync.Mutex
	seq       map[any]bool
	raw       []map[string]any
	rawAt     []time.Time // when the pump took raw[i] (parallel; tests may leave it short)
	rawRows   int
	samplesN  int
	lost      string
	onLost    func(reason string)
	tickHooks []tickHook

	stop context.CancelFunc
	wg   sync.WaitGroup

	last     map[string]any
	hookNext int

	// eventsDecodeErrs is the run of consecutive `events` pages that failed to
	// decode and eventsDecodeText the last error's text. A page that decodes
	// resets the run: only a persistent break (three pages in a row) means the
	// recording lost its combat log, and the repeat's report says so.
	eventsDecodeErrs int
	eventsDecodeText string
	decodeMarked     bool
}

// NewCollector returns the collector for repDir; guids is the setup.json
// guid table (GuidsOf), ledger may be nil. The table is held by pointer: the
// situation adds the guids of the mobs it summons mid-repeat, and the
// sampler must see them.
func NewCollector(client *Client, repDir string, marks *Marks, guids *Guids, ledger *Ledger) *Collector {
	return &Collector{client: client, repDir: repDir, marks: marks, guids: guids,
		ledger: ledger, rawPath: filepath.Join(repDir, "raw-ta.jsonl"),
		samples: filepath.Join(repDir, "samples.jsonl"), seq: map[any]bool{}}
}

// SetGuids points the collector at the repeat's guid table.
func (c *Collector) SetGuids(g *Guids) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.guids = g
}

// OnLost sets the hook the pump and sampler call once with the reason.
func (c *Collector) OnLost(fn func(reason string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onLost = fn
}

// tickHook is one sampler hook with its handle: function values cannot be
// compared, so removal matches the handle.
type tickHook struct {
	id int
	fn func(sample map[string]any)
}

// TickHook adds a sampler hook (situation governors observe through it)
// and returns its handle for RemoveTickHook.
func (c *Collector) TickHook(fn func(sample map[string]any)) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hookNext++
	c.tickHooks = append(c.tickHooks, tickHook{id: c.hookNext, fn: fn})
	return c.hookNext
}

// RemoveTickHook drops a hook added by TickHook; an unknown handle is a
// no-op.
func (c *Collector) RemoveTickHook(id int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.tickHooks {
		if c.tickHooks[i].id == id {
			c.tickHooks = append(c.tickHooks[:i], c.tickHooks[i+1:]...)
			return
		}
	}
}

// LastSample is the sampler's latest compact sample (nil before the first).
func (c *Collector) LastSample() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// Lost is the disconnect reason, "" while the session lives.
func (c *Collector) Lost() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lost
}

// RawRows and Samples count what the collector wrote.
func (c *Collector) RawRows() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rawRows
}

// SamplesN counts the sample rows written.
func (c *Collector) SamplesN() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.samplesN
}

// EventsDecode is the repeat's events-page decode state: the text of the last
// decode error and how many pages in a row failed (0 after a page decoded).
func (c *Collector) EventsDecode() (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.eventsDecodeText, c.eventsDecodeErrs
}

// isDecodeError reports whether err is the bench's own decoding of the page
// that failed (a type or syntax error), not a transport or JSON-RPC failure:
// a timeout must not read as a broken event log.
func isDecodeError(err error) bool {
	var typeErr *json.UnmarshalTypeError
	var syntaxErr *json.SyntaxError
	return errors.As(err, &typeErr) || errors.As(err, &syntaxErr)
}

// noteDecodeError counts a failed `events` page and, on the third in a row,
// writes ONE mark with the error's text: the page's answer and the bench's
// decoder disagree, so every page would fail the same way.
func (c *Collector) noteDecodeError(err error) {
	c.mu.Lock()
	c.eventsDecodeErrs++
	n := c.eventsDecodeErrs
	c.eventsDecodeText = trimLen(err.Error(), 200)
	text := c.eventsDecodeText
	mark := n == 3 && !c.decodeMarked
	if mark {
		c.decodeMarked = true
	}
	c.mu.Unlock()
	if mark {
		c.marks.Add(map[string]any{"kind": "events_decode_failed", "count": n, "error": text})
	}
}

// noteDecodeOK clears the run: a page decoded, so the log is readable.
func (c *Collector) noteDecodeOK() {
	c.mu.Lock()
	c.eventsDecodeErrs = 0
	c.mu.Unlock()
}

func (c *Collector) markLost(reason string) {
	c.mu.Lock()
	if c.lost != "" {
		c.mu.Unlock()
		return
	}
	c.lost = reason
	hook := c.onLost
	stop := c.stop
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	if hook != nil {
		hook(reason)
	}
}

// Start launches the pump and the sampler; Stop waits for both (bounded, so
// a wedged agent cannot hang the run).
func (c *Collector) Start(ctx context.Context) {
	// The files exist even when the serve sends nothing: the normaliser
	// reads raw-ta.jsonl and samples.jsonl, missing or not.
	_ = os.MkdirAll(c.repDir, 0o755)
	for _, path := range []string{c.rawPath, c.samples} {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_ = f.Close()
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.stop = cancel
	c.mu.Unlock()
	c.wg.Add(2)
	go func() { defer c.wg.Done(); c.pump(ctx) }()
	go func() { defer c.wg.Done(); c.sample(ctx) }()
}

// Stop ends both loops, waiting at most 40 s.
func (c *Collector) Stop() {
	c.mu.Lock()
	stop := c.stop
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(40 * time.Second):
	}
}

// pump drains events pages, dedupes by seq, and appends raw-ta.jsonl.
func (c *Collector) pump(ctx context.Context) {
	var since uint64
	for {
		if ctx.Err() != nil {
			return
		}
		page, err := c.client.Events(ctx, since, 1000, 900)
		if err != nil {
			if IsDisconnected(err) {
				c.markLost(trimReason(err.Error()))
				return
			}
			if isDecodeError(err) {
				c.noteDecodeError(err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		c.noteDecodeOK()
		since = page.Next
		if page.Dropped > 0 {
			c.marks.Add(map[string]any{"kind": "events_dropped", "dropped": page.Dropped,
				"oldest": page.Oldest, "next": page.Next})
		}
		for _, row := range page.Events {
			seq := row["seq"]
			c.mu.Lock()
			if c.seq[seqKey(seq)] {
				c.mu.Unlock()
				continue
			}
			c.seq[seqKey(seq)] = true
			c.raw = append(c.raw, row)
			c.rawAt = append(c.rawAt, time.Now())
			c.rawRows++
			c.mu.Unlock()
			appendJSONL(c.rawPath, row)
			if kind, _ := row["kind"].(string); kind == "session" {
				if text := eventText(row); isDisconnect(text) {
					c.markLost("disconnected: " + trimLen(text, 120))
					return
				}
			}
		}
		if len(page.Events) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}

// sample ticks at 1 Hz: status + units(60) into samples.jsonl.
func (c *Collector) sample(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		begin := time.Now()
		st, err := c.client.StatusOf(ctx)
		if err != nil {
			if IsDisconnected(err) {
				c.markLost(trimReason(err.Error()))
				return
			}
			continue
		}
		if !InWorldState(st.State) {
			c.markLost("disconnected: agent state " + orUnknown(st.State))
			return
		}
		units, err := c.client.Units(ctx, sampleUnitsYards)
		if err != nil {
			if IsDisconnected(err) {
				c.markLost(trimReason(err.Error()))
				return
			}
			continue
		}
		rows, sample := c.rows(st, units, ctx)
		for _, row := range rows {
			appendJSONL(c.samples, row)
		}
		c.mu.Lock()
		c.samplesN += len(rows)
		c.last = sample
		hooks := append([]tickHook(nil), c.tickHooks...)
		c.mu.Unlock()
		for _, hook := range hooks {
			hook.fn(sample)
		}
		_ = begin
	}
}

// rows builds one tick's sample rows plus the governor's compact sample.
func (c *Collector) rows(st Status, units []Unit, ctx context.Context) ([]map[string]any, map[string]any) {
	wall := c.marks.NowISO()
	t := c.marks.Rel(wall)
	mono := int64(0)
	if m, ok := st.Raw["mono_ms"]; ok {
		mono = intOf(m)
	}
	hasMono := false
	if _, ok := st.Raw["mono_ms"]; ok && st.Raw["mono_ms"] != nil {
		hasMono = true
	}
	out := []map[string]any{}
	byGUID := map[string]Unit{}
	for _, u := range units {
		byGUID[canonGUID(u.GUID)] = u
	}
	row := func(label, guid string, unit map[string]any, inCombat any, target string, x, y, z any) {
		r := map[string]any{
			"t": t, "wall": wall, "unit": label, "guid": guid,
			"hp": unit["health"], "max_hp": unit["max_health"],
			"power": unit["power"], "max_power": unit["max_power"],
			"auras":     sortedSpellIDs(unit["auras"]),
			"casting":   unit["casting"],
			"in_combat": inCombat,
			"target":    target,
			"x":         x, "y": y, "z": z,
		}
		if hasMono {
			r["mono_ms"] = mono
		}
		out = append(out, r)
	}
	ownGUID := canonGUID(st.GUID)
	own := map[string]any{}
	if u, ok := byGUID[ownGUID]; ok {
		own = u.Raw
	} else if ownGUID != "" {
		// units never lists the player: ask the unit rpc, {} when gone.
		if u, err := c.client.Unit(ctx, st.GUID); err == nil {
			own = u.Raw
		}
	}
	playerUnit := map[string]any{
		"health": st.Health, "max_health": st.MaxHealth,
		"power": st.Power, "max_power": st.MaxPower,
		"auras": ownAuras(own), "casting": own["casting"],
	}
	ownCombat := ownInCombat(st, own, units)
	row("player", ownGUID, playerUnit, ownCombat, canonGUID(st.Target), st.Raw["x"], st.Raw["y"], st.Raw["z"])
	unitRow := func(key, label, guid string) (Unit, bool) {
		if guid == "" {
			return Unit{}, false
		}
		u, ok := byGUID[canonGUID(guid)]
		if !ok {
			return Unit{}, false
		}
		m := map[string]any{
			"health": u.Health, "max_health": u.MaxHealth,
			"power": u.Power, "max_power": u.MaxPower,
			"auras": u.Raw["auras"], "casting": u.Raw["casting"],
		}
		_ = key
		row(label, canonGUID(guid), m, u.InCombat, canonGUID(u.Target), u.Raw["x"], u.Raw["y"], u.Raw["z"])
		return u, true
	}
	guids := Guids{}
	if c.guids != nil {
		guids = *c.guids
	}
	botUnit, botOK := unitRow("bot", "bot", guids.Bot)
	_, _ = unitRow("pet", "pet", guids.Pet)
	extras := map[int]Unit{}
	for i, g := range guids.Extras {
		if u, ok := unitRow("extra", "extra"+itoa(i+1), g); ok {
			extras[i+1] = u
		}
	}
	for _, g := range guids.Mobs {
		unitRow("mob", "mob:"+canonGUID(g), g)
	}
	sample := map[string]any{
		"player": compactSample(st.Health, st.MaxHealth, ownAuras(own), ownCombat, st.Dead),
		"bot":    nil,
	}
	if botOK {
		sample["bot"] = compactSample(botUnit.Health, botUnit.MaxHealth, botUnit.Raw["auras"], botUnit.InCombat, botUnit.Dead)
	}
	for i, g := range guids.Extras {
		_ = g
		if u, ok := extras[i+1]; ok {
			sample["extra"+itoa(i+1)] = compactSample(u.Health, u.MaxHealth, u.Raw["auras"], u.InCombat, u.Dead)
		}
	}
	return out, sample
}

func compactSample(hp, maxHP uint32, auras any, inCombat, dead bool) map[string]any {
	return map[string]any{"hp": hp, "max_hp": maxHP, "pct": pct(hp, maxHP),
		"auras": auraSample(auras), "in_combat": inCombat, "dead": dead}
}

// auraSample is the governor sample's aura list: the sorted spell ids, or nil
// when the unit row carried no aura list (unknown stays unknown: a consumer
// that re-casts on "no aura" must not read nil as "none").
func auraSample(auras any) any {
	if _, ok := auras.([]any); !ok {
		return nil
	}
	return sortedSpellIDs(auras)
}

// ownAuras is the player's aura list from its own unit row.
func ownAuras(own map[string]any) any {
	if own == nil {
		return []any{}
	}
	return own["auras"]
}

// ownInCombat is the player's combat flag: status first when it carries
// one, else the own unit row, else a targeted hostile in combat.
func ownInCombat(st Status, own map[string]any, units []Unit) bool {
	if v, ok := st.Raw["in_combat"]; ok {
		return boolOf(v)
	}
	if v, ok := own["in_combat"]; ok && own != nil {
		return boolOf(v)
	}
	tg := canonGUID(st.Target)
	if tg == "" {
		return false
	}
	for _, u := range units {
		if canonGUID(u.GUID) == tg && !u.Dead {
			if h, _ := u.Raw["hostile"].(bool); h && u.InCombat {
				return true
			}
		}
	}
	return false
}

// pct is round(100*hp/max, 1), 0 on bad input.
func pct(hp, maxHP uint32) float64 {
	if maxHP == 0 {
		return 0
	}
	return round2(100*float64(hp)/float64(maxHP)*10) / 10
}

// LastRawSeq is the highest seq the pump has written (0 before the first
// row): the cursor a trigger proof is taken against.
func (c *Collector) LastRawSeq() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var max uint64
	for _, row := range c.raw {
		if seq := uint64(intOf(row["seq"])); seq > max {
			max = seq
		}
	}
	return max
}

// AuraOnSince reports a fresh `aura_applied` row for spell on target: its
// seq is past the cursor (a row with no seq never counts), it names exactly
// target (a row with no target never counts, nor does another unit's), and
// the pump took it at or after `since` (a stale row cannot prove a trigger).
func (c *Collector) AuraOnSince(seq uint64, spell int, target string, since time.Time) bool {
	want := normGUIDOf(target)
	if want == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, row := range c.raw {
		if kind, _ := row["kind"].(string); kind != "aura_applied" {
			continue
		}
		if int(intOf(row["spell_id"])) != spell {
			continue
		}
		if s := uint64(intOf(row["seq"])); s == 0 || s <= seq {
			continue
		}
		if rowGUID(row, "target") != want {
			continue
		}
		if i >= len(c.rawAt) || c.rawAt[i].Before(since) {
			continue
		}
		return true
	}
	return false
}

// MobCasts returns the first spell_start/spell_go by any of guids (caster
// proof), or nil.
func (c *Collector) MobCasts(guids []string) map[string]any {
	want := map[string]bool{}
	for _, g := range guids {
		want[canonGUID(g)] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, row := range c.raw {
		kind, _ := row["kind"].(string)
		if kind != "spell_start" && kind != "spell_go" {
			continue
		}
		if want[rowGUID(row, "source")] {
			return row
		}
	}
	return nil
}

// EngagedAt returns the first combat row from src at dst (a cast start or
// go, a melee swing, spell damage or a periodic tick): the proof a passive
// target that never turns InCombat was engaged. A row of the dummy casting
// at the bot is not this proof, so source and target are both matched.
func (c *Collector) EngagedAt(src, dst string) map[string]any {
	src, dst = canonGUID(src), canonGUID(dst)
	if src == "" || dst == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, row := range c.raw {
		switch kind, _ := row["kind"].(string); kind {
		case "spell_start", "spell_go", "melee", "spell_damage", "periodic":
		default:
			continue
		}
		if rowGUID(row, "source") == src && rowGUID(row, "target") == dst {
			return row
		}
	}
	return nil
}

// rowGUID is a row's normalised source/target guid (flat or nested).
func rowGUID(row map[string]any, side string) string {
	if v := row[side+"_guid"]; v != nil {
		if s, ok := v.(string); ok && s != "" {
			return canonGUID(s)
		}
	}
	if flat, ok := row[side].(map[string]any); ok {
		if g, ok := flat["guid"].(string); ok {
			return canonGUID(g)
		}
	}
	return ""
}

// sortedSpellIDs sorts a unit's aura list to spell ids, as the sampler's
// `auras` key does.
func sortedSpellIDs(auras any) []any {
	var ids []int64
	switch list := auras.(type) {
	case []any:
		for _, a := range list {
			if m, ok := a.(map[string]any); ok {
				if id, ok := numOf(m["spell_id"]); ok {
					ids = append(ids, int64(id))
				}
			} else if id, ok := numOf(a); ok {
				ids = append(ids, int64(id))
			}
		}
	default:
		return []any{}
	}
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if ids[j] < ids[i] {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

func itoa(i int) string { return strconv.Itoa(i) }

func seqKey(seq any) any {
	switch t := seq.(type) {
	case string, float64, bool, nil:
		return t
	default:
		return jsonKey(seq)
	}
}

func jsonKey(v any) string {
	b, _ := json.Marshal(v)
	return "json:" + string(b)
}

func eventText(row map[string]any) string {
	if s, ok := row["text"].(string); ok {
		return s
	}
	if d, ok := row["data"].(map[string]any); ok {
		if s, ok := d["text"].(string); ok {
			return s
		}
	}
	return ""
}

func isDisconnect(text string) bool {
	s := strings.ToLower(text)
	for _, sub := range disconnectSubs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func trimReason(s string) string { return trimLen(s, 120) }

func trimLen(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func appendJSONL(path string, row any) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	line, err := json.Marshal(row)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
}
