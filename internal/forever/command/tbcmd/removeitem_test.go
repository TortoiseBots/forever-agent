package tbcmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/command"
)

// The test kit's own forms, as TB-COMMANDS.md writes them: an item instance is
// named by its GUID low part (decimal) in additem's created= and unequip's
// guid=, `removeitem` takes the item id and a count (never a GUID), and
// `itemscan` names a carried count (inv=), never the instances.

const (
	testItemGUID  = "0000000000000000000000000000beef"
	testCounter   = "9001"
	createdAnswer = "additem bot=Bheal item=1708 created=9001;9002"
)

// The give's own answer names the instances it created by their low parts; the
// bench records exactly those (the 2026-11-29 sweep's module printed them so).
func TestAddItemInstancesReadsTheLowPartCreatedList(t *testing.T) {
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		if line != ".tb additem Bheal 1708 20" {
			t.Fatalf("unexpected line %q", line)
		}
		return reply(o, "TortoiseBots: Bheal now has 25 of item 1708.", createdAnswer), nil
	}})
	res, _, err := c.AddItemInstances(context.Background(), "Bheal", 1708, 20)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasCreated || len(res.Created) != 2 || res.Created[0] != "9001" || res.Created[1] != "9002" {
		t.Fatalf("the created instances must be read as the module names them: %+v", res)
	}
}

// A GUID text (the serve reports 16-hex) names the same instance as its
// counter: the module takes the counter, and the record stores that form.
func TestItemInstanceGUIDConvertsAHexTextToItsCounter(t *testing.T) {
	for in, want := range map[string]string{
		"0x000000000000beef":                 "48879",
		"0x0000000000000000000000000000beef": "48879",
		"000000beef":                         "48879",
		"beef":                               "48879",
		"9001":                               "9001",
	} {
		got, err := ItemInstanceGUID(in)
		if err != nil || got != want {
			t.Errorf("ItemInstanceGUID(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0x", "zz", "0x100000000000000000000000000000000"} {
		if _, err := ItemInstanceGUID(bad); err == nil {
			t.Errorf("ItemInstanceGUID(%q) must fail", bad)
		}
	}
}

// No record is no evidence: HasCreated false, no error. A record for another
// character or item is a bad report, never a grant.
func TestAddItemInstancesWithoutOrWithAForeignRecord(t *testing.T) {
	answer := "TortoiseBots: Bheal now has 25 of item 1708."
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		return reply(o, answer), nil
	}})
	res, _, err := c.AddItemInstances(context.Background(), "Bheal", 1708, 1)
	if err != nil || res.HasCreated || len(res.Created) != 0 {
		t.Fatalf("an answer without the record names nothing: %+v %v", res, err)
	}
	answer = "additem bot=Bheal item=1709 created=9001"
	if _, _, err := c.AddItemInstances(context.Background(), "Bheal", 1708, 1); !errors.Is(err, ErrBadReport) {
		t.Fatalf("a record for another item must be a bad report: %v", err)
	}
	answer = "additem bot=Bheal item=1708 created=zz"
	if _, _, err := c.AddItemInstances(context.Background(), "Bheal", 1708, 1); !errors.Is(err, ErrBadReport) {
		t.Fatalf("a malformed created= value must be a bad report: %v", err)
	}
	answer = "additem bot=Bheal item=1708 created="
	res, _, err = c.AddItemInstances(context.Background(), "Bheal", 1708, 1)
	if err != nil || !res.HasCreated || len(res.Created) != 0 {
		t.Fatalf("an empty created= is a merge, not an error: %+v %v", res, err)
	}
}

// The removal form is the module's: the item id and a count, never a GUID. The
// 2026-11-29 sweep's module reads `guid` there as a bad item id.
func TestRemoveItemByIDSendsTheIDForm(t *testing.T) {
	var sent []string
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		sent = append(sent, line)
		if line != ".tb removeitem Bheal 1708 3" {
			t.Fatalf("unexpected line %q", line)
		}
		return reply(o, "removeitem bot=Bheal item=1708 removed=3 left=0"), nil
	}})
	res, _, err := c.RemoveItemByID(context.Background(), "Bheal", 1708, 3)
	if err != nil {
		t.Fatalf("removal: %v", err)
	}
	if res.Removed != 3 || res.Left != 0 || res.Item != 1708 || !strings.EqualFold(res.Bot, "Bheal") {
		t.Fatalf("parsed answer %+v", res)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %v, want one line", sent)
	}
}

// No count is the module's "all of it": the line stays short.
func TestRemoveItemByIDWithoutACountSendsTheIDOnly(t *testing.T) {
	var sent []string
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		sent = append(sent, line)
		return reply(o, "removeitem bot=Bheal item=1708 removed=3 left=0"), nil
	}})
	if _, _, err := c.RemoveItemByID(context.Background(), "Bheal", 1708, 0); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0] != ".tb removeitem Bheal 1708" {
		t.Fatalf("sent %v", sent)
	}
}

func TestRemoveItemByIDRefusesWrongOrMissingRecords(t *testing.T) {
	cases := map[string]string{
		"wrong bot":     "removeitem bot=Other item=1708 removed=1 left=3",
		"wrong item":    "removeitem bot=Bheal item=1709 removed=1 left=3",
		"no removed":    "removeitem bot=Bheal item=1708 left=3",
		"no left":       "removeitem bot=Bheal item=1708 removed=1",
		"not a number":  "removeitem bot=Bheal item=1708 removed=x left=3",
		"no record":     "TortoiseBots: Bheal now has 0 of item 1708.",
		"usage refusal": "TortoiseBots: usage: .tb removeitem <character> <item id> [count]",
		"named refusal": "TortoiseBots: Bheal is not a logged-in bot.",
	}
	for name, answer := range cases {
		c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
			return reply(o, answer), nil
		}})
		if _, _, err := c.RemoveItemByID(context.Background(), "Bheal", 1708, 1); err == nil {
			t.Errorf("%s: %q must not read as a removal", name, answer)
		} else if name == "named refusal" && !IsRefusal(err) {
			t.Errorf("%s: want a refusal, got %v", name, err)
		} else if name == "no record" && !errors.Is(err, ErrBadReport) {
			t.Errorf("%s: want a bad report, got %v", name, err)
		}
	}
}

// The instance unequip names the GUID low part, never a slot, and reads the
// module's result word.
func TestUnequipItemInstanceSendsTheLowPartAndReadsTheResult(t *testing.T) {
	var sent []string
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		sent = append(sent, line)
		if line != ".tb unequip Bheal guid "+testCounter {
			t.Fatalf("unexpected line %q", line)
		}
		return reply(o, "unequip bot=Bheal guid="+testCounter+" item=7720 result=unequipped bag=255 slot=23"), nil
	}})
	res, _, err := c.UnequipItemInstance(context.Background(), "Bheal", testCounter)
	if err != nil || !res.Moved() || res.Item != 7720 || !res.HasPos || res.Bag != 255 || res.Slot != 23 {
		t.Fatalf("unequip: %+v %v", res, err)
	}
}

// A refusal is the module's record, not a transport error: not-worn is how a
// copy that is already in the bags answers.
func TestUnequipItemInstanceReadsARefusalRecord(t *testing.T) {
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		return reply(o, "unequip bot=Bheal guid="+testCounter+" item=7720 result=refused why=not-worn"), nil
	}})
	res, _, err := c.UnequipItemInstance(context.Background(), "Bheal", testCounter)
	if err != nil {
		t.Fatal(err)
	}
	if res.Moved() || res.Why != "not-worn" {
		t.Fatalf("a not-worn refusal must be readable: %+v", res)
	}
}

func TestUnequipItemInstanceRefusesAForeignAnswer(t *testing.T) {
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		return reply(o, "unequip bot=Bheal guid=9002 result=unequipped bag=255 slot=1"), nil
	}})
	if _, _, err := c.UnequipItemInstance(context.Background(), "Bheal", testCounter); !errors.Is(err, ErrBadReport) {
		t.Fatalf("an answer for another instance must be a bad report: %v", err)
	}
	c = NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		return reply(o, "TortoiseBots: usage: .tb unequip [<character>] guid <item guid>"), nil
	}})
	if _, _, err := c.UnequipItemInstance(context.Background(), "Bheal", testCounter); err == nil {
		t.Fatal("a usage line must not read as an unequip")
	}
}

// The instance removal names the GUID low part and reads the module's own
// record, whatever the module adds after it (left= and from= are kept, never
// required).
func TestRemoveItemInstanceSendsTheGuidAndReadsTheRecord(t *testing.T) {
	var sent []string
	c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
		sent = append(sent, line)
		if line != ".tb removeitem Bheal guid "+testCounter {
			t.Fatalf("unexpected line %q", line)
		}
		return reply(o, "removeitem bot=Bheal guid="+testCounter+" item=7720 removed=1 left=0 from=worn"), nil
	}})
	res, _, err := c.RemoveItemInstance(context.Background(), "Bheal", testCounter)
	if err != nil {
		t.Fatalf("instance removal: %v", err)
	}
	if res.Removed != 1 || !res.HasLeft || res.Left != 0 || res.Item != 7720 || res.From != "worn" || res.GUID != testCounter {
		t.Fatalf("parsed answer %+v", res)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %v, want one line", sent)
	}
}

// A module without the instance form answers the id form's usage line (it read
// `guid` as an item id): that is unsupported, never a removal and never a plain
// refusal the caller could read as "nothing to do".
func TestRemoveItemInstanceReportsAModuleWithoutTheForm(t *testing.T) {
	for _, answer := range []string{
		"TortoiseBots: usage: .tb removeitem <character> <item id> [count]",
		"TortoiseBots: unknown command removeitem",
	} {
		c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
			return reply(o, answer), nil
		}})
		if _, _, err := c.RemoveItemInstance(context.Background(), "Bheal", testCounter); !errors.Is(err, ErrRemoveItemInstanceUnsupported) {
			t.Errorf("%q must report the form unsupported: %v", answer, err)
		}
	}
}

// The answer must name the asked character and instance; another instance's
// record is a bad report, never a proof this one went.
func TestRemoveItemInstanceRefusesAForeignRecord(t *testing.T) {
	cases := []string{
		"removeitem bot=Bheal guid=9002 item=7720 removed=1 left=0",
		"removeitem bot=Other guid=" + testCounter + " item=7720 removed=1 left=0",
		"removeitem bot=Bheal guid=" + testCounter + " item=7720 removed=x left=0",
		"removeitem bot=Bheal guid=" + testCounter + " item=7720 left=0",
	}
	for _, answer := range cases {
		c := NewClient(&fakeRunner{script: func(line string, o command.Options) (*command.Reply, error) {
			return reply(o, answer), nil
		}})
		if _, _, err := c.RemoveItemInstance(context.Background(), "Bheal", testCounter); !errors.Is(err, ErrBadReport) {
			t.Errorf("%q must be a bad report: %v", answer, err)
		}
	}
}
