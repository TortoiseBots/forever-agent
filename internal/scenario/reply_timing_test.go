package scenario

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// A gm or bot step's quiet_ms and wait_ms reach the serve method's params; a step without them sends the line alone.
func TestForeverGMAndBotStepsCarryReplyTiming(t *testing.T) {
	f := parseFile(t, `{"scenario":"t","sessions":{"A":{"rpc":"127.0.0.1:8774","server":"forever"}},"settle_s":0,"steps":[
		{"do":"gm","session":"A","text":".gps","quiet_ms":300,"wait_ms":2000},
		{"do":"bot","session":"A","command":"who","quiet_ms":250},
		{"do":"gm","session":"A","text":".gps"}
	]}`)
	a := &fakeForeverCaller{char: "A"}
	clk := newFakeClock()
	r := &Runner{Sessions: map[string]Caller{"A": bindForeverFake(a, clk)}, Now: clk.Now, Sleep: clk.Sleep, Out: io.Discard}
	if _, err := r.Run(context.Background(), f); err != nil {
		t.Fatalf("Run: %v", err)
	}
	params := func(c fakeCall) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(c.Params, &m)
		return m
	}
	gm := a.called("gm")
	if len(gm) != 2 {
		t.Fatalf("gm calls %d, want 2", len(gm))
	}
	if p := params(gm[0]); p["quiet_ms"] != float64(300) || p["wait_ms"] != float64(2000) {
		t.Fatalf("first gm params %v", p)
	}
	if p := params(gm[1]); len(p) != 1 {
		t.Fatalf("a gm step without timing sent %v", p)
	}
	bot := a.called("bot")
	if len(bot) != 1 {
		t.Fatalf("bot calls %d, want 1", len(bot))
	}
	if p := params(bot[0]); p["quiet_ms"] != float64(250) || p["wait_ms"] != nil {
		t.Fatalf("bot params %v", p)
	}
}

// quiet_ms and wait_ms are checked at load: 0 to 30000, and only on gm and bot steps.
func TestParseReplyTimingBounds(t *testing.T) {
	for _, c := range []struct{ step, want string }{
		{`{"do":"gm","session":"A","text":".gps","quiet_ms":-1}`, "bad quiet_ms (0-30000)"},
		{`{"do":"gm","session":"A","text":".gps","wait_ms":30001}`, "bad wait_ms (0-30000)"},
		{`{"do":"bot","session":"A","command":"who","quiet_ms":"fast"}`, "bad quiet_ms (0-30000)"},
		{`{"do":"rpc","session":"A","method":"status","quiet_ms":100}`, `unknown field "quiet_ms"`},
	} {
		data := `{"scenario":"x","sessions":{"A":{"rpc":"127.0.0.1:8774","server":"forever"}},"steps":[` + c.step + `]}`
		_, err := Parse([]byte(data), nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: got %v, want %q", c.step, err, c.want)
		}
	}
}

// A Turtle session's gm has no reply timing: the step is an ERROR, not a call that drops the values.
func TestTurtleGMStepRefusesReplyTiming(t *testing.T) {
	f := parseFile(t, `{"scenario":"t","sessions":{"A":{"rpc":"127.0.0.1:8774"}},"steps":[
		{"do":"gm","session":"A","text":".gps","quiet_ms":300}
	]}`)
	a := &fakeCaller{}
	res, _ := runWith(t, f, map[string]*fakeCaller{"A": a}, nil, newFakeClock())
	if res.Errors != 1 || res.Exit != 15 {
		t.Fatalf("%+v", res)
	}
}
