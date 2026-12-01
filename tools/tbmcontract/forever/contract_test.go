package forever_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tbmcontract "github.com/pjerra/forever-agent/contract/tbm"
	"github.com/pjerra/forever-agent/internal/forever/tbmproto"
)

func requireAddonAndLua(t *testing.T) string {
	t.Helper()
	strict := os.Getenv("TBM_CONTRACT_STRICT") == "1"
	skipOrFail := func(why string) {
		if strict {
			t.Fatal(why)
		}
		t.Skip(why)
	}
	if _, err := exec.LookPath("lua5.1"); err != nil {
		skipOrFail("tbm-forever-contract: SKIPPED, lua5.1 not found (apt install lua5.1)")
	}
	cmd := exec.Command("sh", "./fetch.sh")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if os.Getenv("TBFM_ADDON_DIR") != "" || strict {
			t.Fatalf("fetch TBFM: %s", msg)
		}
		t.Skipf("tbm-forever-contract: SKIPPED, %s", msg)
	}
	return strings.TrimSpace(stdout.String())
}

func writeCaseFiles(t *testing.T, cases []tbmproto.Case) string {
	t.Helper()
	dir := t.TempDir()
	for _, c := range cases {
		data, err := fs.ReadFile(tbmcontract.V1, "v1/cases/"+c.Name+".case")
		if err != nil {
			t.Fatalf("read embedded case %s: %v", c.Name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, c.Name+".case"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestForeverContract(t *testing.T) {
	addonDir := requireAddonAndLua(t)
	cases, err := tbmproto.LoadCases(tbmcontract.V1, "v1/cases")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 28 {
		t.Fatalf("want 28 v1 cases, got %d", len(cases))
	}
	caseDir := writeCaseFiles(t, cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			out, err := exec.Command("lua5.1", "contract.lua", addonDir, filepath.Join(caseDir, c.Name+".case")).CombinedOutput()
			if err != nil {
				t.Fatalf("contract.lua %s failed (%v):\n%s", c.Name, err, strings.TrimSpace(string(out)))
			}
		})
	}
}

// pinnedAddonVersion is the TortoiseBotsForeverManager release the cases were
// last verified against. fetch.sh pins the commit; this pins what that commit
// says it is, so a pin that silently ages out fails instead of drifting.
const pinnedAddonVersion = "2.4.1-forever.3"

func TestPinnedAddonVersion(t *testing.T) {
	addonDir := requireAddonAndLua(t)
	b, err := os.ReadFile(filepath.Join(addonDir, "TortoiseBotsForeverManager.toc"))
	if err != nil {
		t.Fatalf("read TBFM toc: %v", err)
	}
	version := ""
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "## Version:"); ok {
			version = strings.TrimSpace(v)
			break
		}
	}
	if version != pinnedAddonVersion {
		t.Fatalf("pinned add-on is version %q, the contract was verified against %q (bump fetch.sh or the constant together)", version, pinnedAddonVersion)
	}
}

func TestDriverRejectsBrokenCase(t *testing.T) {
	addonDir := requireAddonAndLua(t)
	cases := map[string]string{
		"broken-version": "case broken-version\nrecv system TBM:VERSION|v0.1.0-forever\nexpect hello.version wrong-version\n",
		"broken-roster":  "case broken-roster\nrecv system TBM:ROSTER_BEGIN|2\nrecv system TBM:ROSTER|101|Alpha|1|online|1|Elwynn|-|Warrior\nrecv system TBM:ROSTER_END\nexpect roster.committed true\n",
		// The add-on commits action,roster; an expect naming only action must fail.
		"broken-verbs": "case broken-verbs\nrecv system TBM:VERBS_BEGIN|2\nrecv system TBM:VERBS|action,roster\nrecv system TBM:VERBS_END\nexpect hello.has_verbs true\nexpect hello.verbs action\n",
	}
	dir := t.TempDir()
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, name+".case")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("lua5.1", "contract.lua", addonDir, p).CombinedOutput()
			if err == nil {
				t.Fatalf("expected broken case %s to fail, got pass:\n%s", name, string(out))
			}
			if !strings.Contains(string(out), "MISMATCH") {
				t.Fatalf("expected MISMATCH output on %s, got:\n%s", name, string(out))
			}
		})
	}
}

// rawReplayCase turns a raw capture (the case recv records `forever tbm-check
// --tbm-raw` appends) into a case body: the recv records, then the expect
// lines the reference reader's own run implies. It returns the case name and
// the file text.
func rawReplayCase(t *testing.T, path string) (name, body string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read raw capture %s: %v", filepath.Base(path), err)
	}
	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	var safe strings.Builder
	for _, ch := range stem {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '-', ch == '_', ch == '.':
			safe.WriteRune(ch)
		default:
			safe.WriteByte('-')
		}
	}
	stem = safe.String()
	if stem == "" {
		stem = "capture"
	}
	name = "raw-" + stem

	var src strings.Builder
	fmt.Fprintf(&src, "case %s\ndesc %s\n", name, base)
	for _, line := range strings.Split(string(data), "\n") {
		src.WriteString(strings.TrimSuffix(line, "\r"))
		src.WriteByte('\n')
	}
	c, err := tbmproto.ParseCase(name, []byte(src.String()))
	if err != nil {
		t.Fatalf("raw capture %s is not a case recv capture: %v", base, err)
	}
	rd := tbmproto.NewReader()
	for _, rec := range c.Records {
		if rec.Kind != "recv" {
			continue
		}
		f := rec.Fields
		if f[0] == "addon" {
			rd.Feed(tbmproto.Incoming{Kind: "addon", Channel: f[1], Prefix: f[2], Text: f[3]})
		} else {
			rd.Feed(tbmproto.Incoming{Kind: "system", Text: f[1]})
		}
	}
	rd.Finish()
	src.WriteString(strings.Join(tbmproto.Expectations(rd.Result()), "\n"))
	src.WriteByte('\n')
	return name, src.String()
}

// runRawCase writes the case rawReplayCase builds and runs it through the
// pinned add-on exactly as TestForeverContract does.
func runRawCase(t *testing.T, addonDir, path string) (string, error) {
	t.Helper()
	name, body := rawReplayCase(t, path)
	p := filepath.Join(t.TempDir(), name+".case")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("lua5.1", "contract.lua", addonDir, p).CombinedOutput()
	return string(out), err
}

// TestForeverRawReplay replays raw captures through the pinned add-on and
// compares the add-on's state with the expect lines the reference reader
// derives: TBM_RAW names captures (space separated, kept out of the
// repository); the synthetic sample runs always so CI covers the path.
func TestForeverRawReplay(t *testing.T) {
	addonDir := requireAddonAndLua(t)
	raw := strings.Fields(os.Getenv("TBM_RAW"))
	if len(raw) == 0 {
		t.Run("captures", func(t *testing.T) {
			t.Skip("TBM_RAW is empty: no capture to replay")
		})
	}
	for i, p := range raw {
		p := p
		t.Run(fmt.Sprintf("capture%02d-%s", i, filepath.Base(p)), func(t *testing.T) {
			out, err := runRawCase(t, addonDir, p)
			if err != nil {
				t.Fatalf("raw capture %s replay failed (%v):\n%s", filepath.Base(p), err, strings.TrimSpace(out))
			}
		})
	}

	sample := filepath.Join("testdata", "raw-sample.txt")
	t.Run("raw-sample", func(t *testing.T) {
		out, err := runRawCase(t, addonDir, sample)
		if err != nil {
			t.Fatalf("synthetic raw sample failed (%v):\n%s", err, strings.TrimSpace(out))
		}
	})

	// One recv line cut mid-field must change the reader's problem count, so
	// the replay proves it compares and does not only run the add-on.
	t.Run("raw-sample-doctored", func(t *testing.T) {
		data, err := os.ReadFile(sample)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		cut := false
		for i, line := range lines {
			if strings.Contains(line, "TBM:PROTO|") && strings.HasSuffix(line, "1") {
				lines[i] = line[:len(line)-1]
				cut = true
				break
			}
		}
		if !cut {
			t.Fatal("synthetic raw sample has no TBM:PROTO line to cut")
		}
		p := filepath.Join(t.TempDir(), "raw-sample-doctored.txt")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := runRawCase(t, addonDir, p)
		if err == nil {
			t.Fatalf("doctored raw sample passed, want a problems.count mismatch:\n%s", out)
		}
		if !strings.Contains(out, "MISMATCH") || !strings.Contains(out, "problems.count") {
			t.Fatalf("doctored raw sample failed for another reason:\n%s", out)
		}
	})
}
