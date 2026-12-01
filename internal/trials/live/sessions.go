package live

// sessions.go: the bot sessions the bench itself started.
//
// The rule this file implements (Forever #278): a session is the bench's only
// if the bench itself started THAT login and still holds its proof — the
// identity the server gives that login, recorded at the moment the bench
// logged it in. If the server cannot show that same identity now, the bench
// does NOT log it out: the setup SKIPS the trial with the reason and the
// teardown leaves the session and reports it.
//
// `.tb login` answers "already logged in or loading" when a session is online
// under the pool character's name, and that answer names no session owner:
// the session can be a human's login, a hire of another runner, or a
// character that logged in again after the bench's own login ended. So the
// bench records, when its own login succeeds:
//
//	{server, account, character, guid, master, process}
//
// server, account and character name the record; guid is the character GUID
// the server's own roster gave that login (the module's text roster carries
// no GUID, so it is read from the serve's roster or the unit list, both the
// server's answer); master is the slot character the login named (`.tb login
// <bot> <player>`, whose binding the module reports per online session); and
// process is the identity of the bench process that wrote the record.
//
// The proof is read at execution time and every part of it must still be
// there: the server must show the same character GUID, as an online bot bound
// to the same master, and the record must have been written by the process
// asking. The last part is what makes the record "this login": the server
// reports no per-login handle, so a record left by an earlier process cannot
// be shown to describe a session online now — a replacement login of the same
// character under the same master (which the module's master binding alone
// cannot tell apart) is left alone. A record that cannot be read, a missing
// GUID, a server GUID that differs, a master that differs, or an unreadable
// roster proves nothing (fail closed), and the reason says which.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pjerra/forever-agent/internal/forever/command/tbcmd"
)

// BenchSession is one bot session the bench started: the server, the slot's
// account, the pool character, the character GUID the server's roster gave
// that login, and the master the login named. The GUID and the master are the
// login's server-visible identity: both must be shown again before the bench
// ends anything. Process is the bench process that wrote the record: only it
// may act on the record, so a record left by an earlier run is never read as
// proof of a session online now. `At` is when the login happened, for a
// reader of the file; it is never part of the match.
type BenchSession struct {
	Server    string `json:"server"`
	Account   string `json:"account"`
	Character string `json:"character"`
	GUID      string `json:"guid,omitempty"`
	Master    string `json:"master,omitempty"`
	Process   string `json:"process,omitempty"`
	At        string `json:"at,omitempty"`
}

// sameSession reports whether two records describe the same session.
func sameSession(a, b BenchSession) bool {
	return strings.EqualFold(a.Server, b.Server) && strings.EqualFold(a.Account, b.Account) &&
		strings.EqualFold(a.Character, b.Character)
}

// benchProcess is the identity of this bench process: the only one a session
// record proves. A record written by another process is left alone, because
// the server reports no per-login handle to match it against a session online
// now.
var benchProcess = newBenchProcess()

// newBenchProcess makes the process identity: random bytes, so two processes
// on one slot never share it, with a fallback that is still unique enough
// (pid and start time) when the system entropy source fails.
func newBenchProcess() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
}

// sessionFile is the bench-started sessions of one slot character on one
// server.
type sessionFile struct {
	path string
	mu   sync.Mutex
	mem  []BenchSession // used when path is empty
}

var sessionMu sync.Mutex // one process, one file: serialise read-modify-write

// SessionPathFor is the session record file of a slot character's bench
// runs on one server: <state dir>/bench-sessions-<server>-<player>.json,
// beside the item grants.
func SessionPathFor(server, player string) string {
	safe := func(in string) string {
		return strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == 0 || r == ':' {
				return '_'
			}
			return r
		}, in)
	}
	return filepath.Join(ArenaStateDir(), "bench-sessions-"+safe(server)+"-"+safe(player)+".json")
}

// load reads the file. A missing file is no records; an unreadable file, or
// one that is not a list of sessions, is an error: an empty list would read
// as "the bench started nothing" and could leave a bench session behind.
func (s *sessionFile) load() ([]BenchSession, error) {
	if s.path == "" {
		return append([]BenchSession(nil), s.mem...), nil
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	var out []BenchSession
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	for i, rec := range out {
		if strings.TrimSpace(rec.Server) == "" || strings.TrimSpace(rec.Account) == "" ||
			strings.TrimSpace(rec.Character) == "" {
			return nil, fmt.Errorf("%s: record %d names no server, account or character", s.path, i+1)
		}
	}
	return out, nil
}

func (s *sessionFile) store(list []BenchSession) error {
	if s.path == "" {
		s.mem = append([]BenchSession(nil), list...)
		return nil
	}
	if len(list) == 0 {
		if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, _ := json.Marshal(list)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// add records one started session; the record already stored for the same
// server, account and character is refreshed (its GUID and time). A record
// added without a process is one this process records now.
func (s *sessionFile) add(rec BenchSession) error {
	if strings.TrimSpace(rec.Server) == "" || strings.TrimSpace(rec.Account) == "" ||
		strings.TrimSpace(rec.Character) == "" {
		return fmt.Errorf("a session record needs its server, account and character")
	}
	if rec.Process == "" {
		rec.Process = benchProcess
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	kept := list[:0]
	for _, have := range list {
		if !sameSession(have, rec) {
			kept = append(kept, have)
		}
	}
	return s.store(append(kept, rec))
}

// remove drops the record of one session, once its logout is proved.
func (s *sessionFile) remove(rec BenchSession) error {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	kept := list[:0]
	for _, have := range list {
		if !sameSession(have, rec) {
			kept = append(kept, have)
		}
	}
	return s.store(kept)
}

// forSession finds the record that proves the bench started server+account+
// character. An empty account is no proof: a record without one could match
// another runner's account.
func (s *sessionFile) forSession(server, account, character string) (BenchSession, bool, error) {
	if strings.TrimSpace(account) == "" {
		return BenchSession{}, false, nil
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return BenchSession{}, false, err
	}
	want := BenchSession{Server: server, Account: account, Character: character}
	for _, rec := range list {
		if sameSession(rec, want) {
			return rec, true, nil
		}
	}
	return BenchSession{}, false, nil
}

// sessions is the provisioner's session file (in memory when no path).
func (p *Provisioner) sessions() *sessionFile {
	p.initFiles() // the same once initialises both files
	return p.sessionLog
}

// recordSession writes the record of a session this trial just started,
// carrying the character GUID the server's roster has given it so far. A
// record that cannot be written is ledgered, not fatal: this run can still
// log the hire out, and a later setup ends only a session it can prove (a
// missing record makes it leave the session alone and SKIP).
func (p *Provisioner) recordSession(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	if strings.TrimSpace(p.Account) == "" {
		p.Ledger.Add(map[string]any{"kind": "session_unrecorded", "bot": name,
			"why": "the slot has no account recorded, so the session cannot be proved later"})
		return
	}
	rec := BenchSession{Server: p.Server, Account: p.Account, Character: name,
		GUID: p.charGUID(name), Master: p.Player, Process: benchProcess,
		At: time.Now().UTC().Format(time.RFC3339)}
	if err := p.sessions().add(rec); err != nil {
		p.Ledger.Add(map[string]any{"kind": "session_unrecorded", "bot": name, "why": err.Error()})
	}
}

// forgetSession drops a session's record once its logout is proved.
func (p *Provisioner) forgetSession(name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	_ = p.sessions().remove(BenchSession{Server: p.Server, Account: p.Account, Character: name})
}

// ownsSession reports whether the session online under name right now is the
// one the bench started. The record supplies the login's identity: the
// character GUID the server gave it, the master it named, and the process
// that recorded it. The proof is read now and every part must still hold:
//
//   - the record must have been written by this process (an earlier run's
//     record names no session online now);
//   - it must name the character GUID (without one the server's identity for
//     the login is unknown);
//   - the server must show that same GUID for the character (the serve's
//     roster names it, or its unit row does);
//   - the module's roster must name the character as an online bot bound to
//     the recorded master (the caller's master, when it holds this run's
//     login, must be that master).
//
// The name alone proves nothing: a character can be logged in again after the
// bench's login ended (a human, a pool login, another runner), and that
// session must never be ended by this bench. A record file that cannot be
// read, a missing record, GUID and master, or a roster that cannot be read
// proves nothing (fail closed), and the reason says so.
func (p *Provisioner) ownsSession(ctx context.Context, name, master string) (bool, string) {
	if strings.TrimSpace(p.Account) == "" {
		return false, "the slot has no account recorded, so no session is proved to be the bench's own"
	}
	rec, ok, err := p.sessions().forSession(p.Server, p.Account, name)
	if err != nil {
		return false, "the bench's session records are unreadable: " + trimReason(err.Error())
	}
	if !ok {
		return false, "the bench holds no record of starting it (server " + orDash(p.Server) +
			", this slot's account, character " + name + ")"
	}
	if strings.TrimSpace(rec.GUID) == "" {
		return false, "the bench's record of the session names no character guid, so the server cannot show the login's identity"
	}
	liveGUID := p.unitGUIDOf(ctx, name)
	if strings.TrimSpace(liveGUID) == "" {
		return false, "the server shows no character guid for " + name + " now, so the session online cannot be matched to the login the bench recorded (" + rec.GUID + ")"
	}
	if !strings.EqualFold(liveGUID, rec.GUID) {
		return false, "the server shows guid " + liveGUID + " for " + name + ", not " + rec.GUID +
			" as the bench's own login recorded: this is not that login"
	}
	if strings.TrimSpace(rec.Process) == "" || rec.Process != benchProcess {
		return false, "the bench's record of " + name + " was written by an earlier run, and the server reports no per-login identity for it: the session online now cannot be shown to be that login"
	}
	if strings.TrimSpace(master) != "" && !strings.EqualFold(master, rec.Master) {
		return false, "the bench's record names " + orDash(rec.Master) + " as the login's master, not " + master
	}
	master = rec.Master
	if strings.TrimSpace(master) == "" {
		return false, "the bench's record of the session names no master, so no live session can be matched to it"
	}
	live, why := p.liveSession(ctx, master, name)
	if why != "" {
		return false, why
	}
	if !live.Online || !live.HasBot || !live.Bot {
		return false, "the live session under " + name + " is not a bot session the module runs (the party roster of " +
			master + " does not name it as an online bot)"
	}
	if !live.HasMaster || !strings.EqualFold(live.Master, master) {
		liveMaster := "nobody"
		if live.HasMaster && strings.TrimSpace(live.Master) != "" {
			liveMaster = live.Master
		}
		return false, "the live session under " + name + " is bound to " + liveMaster +
			", not to " + master + " as the bench's own login was: it logged in after the bench's session"
	}
	return true, ""
}

// liveSession reads the module's roster of master's party and returns the row
// that names the online session under character. It is the session identity
// the bench can read now: the module prints, for every online member it runs
// as a bot, the master that session was logged in with. A roster it cannot
// read is no proof (fail closed), and why says so.
func (p *Provisioner) liveSession(ctx context.Context, master, character string) (tbcmd.PartyMember, string) {
	tctx, cancel := p.ctxOf(ctx)
	defer cancel()
	rep, err := p.TB.Party(tctx, master)
	if err != nil {
		return tbcmd.PartyMember{}, "the module's party roster of " + master + " is unreadable: " + trimReason(err.Error())
	}
	for _, m := range rep.Members {
		if strings.EqualFold(m.Name, character) {
			return m, ""
		}
	}
	return tbcmd.PartyMember{}, "the live session under " + character + " is not in " + master +
		"'s party roster, so the module does not tie it to a login from that character"
}
