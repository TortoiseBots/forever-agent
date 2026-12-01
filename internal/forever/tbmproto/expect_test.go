package tbmproto_test

import (
	"reflect"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/tbmproto"
)

// TestExpectations pins the expect lines the reader derives from one run: the
// three counts, the malformed ack as a problem with its code, and the hello
// fields of the trailer it read.
func TestExpectations(t *testing.T) {
	r := tbmproto.NewReader()
	for _, line := range []string{
		"TBM:ACTION_ACK|follow|party|3|-",
		"TBM:ACTION_ERR|pull|no-bots|No bot in the party leads.",
		"TBM:ACTION_ACK|follow|party|many|-",
		"TBM:VERSION|v0.1.0-forever",
		"TBM:PROTO|1|1",
		"TBM:CAPS|behavior,inventory",
		"TBM:TRANSPORT|party",
	} {
		r.Feed(tbmproto.Incoming{Kind: "system", Text: line})
	}
	r.Finish()

	want := []string{
		"expect hello.complete true",
		"expect hello.transport party",
		"expect hello.proto 1",
		"expect hello.min_addon 1",
		"expect hello.version v0.1.0-forever",
		"expect hello.caps behavior,inventory",
		"expect hello.check ok",
		"expect hello.has_verbs false",
		"expect hello.latest_module -",
		"expect hello.latest_addon -",
		"expect roster.count 0",
		"expect ack.count 1",
		"expect err.count 1",
		"expect problems.count 1",
		"expect problem.0 bad-number",
	}
	got := tbmproto.Expectations(r.Result())
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Expectations:\ngot  %q\nwant %q", got, want)
	}
}

// TestExpectationsNoHello checks that a result with no hello line names no
// hello path, so a capture that never heard the trailer does not claim one.
func TestExpectationsNoHello(t *testing.T) {
	r := tbmproto.NewReader()
	r.Feed(tbmproto.Incoming{Kind: "system", Text: "TBM:ACTION_ACK|follow|party|1|-"})
	r.Finish()

	want := []string{"expect roster.count 0", "expect ack.count 1", "expect err.count 0", "expect problems.count 0"}
	if got := tbmproto.Expectations(r.Result()); !reflect.DeepEqual(got, want) {
		t.Fatalf("Expectations:\ngot  %q\nwant %q", got, want)
	}
}
