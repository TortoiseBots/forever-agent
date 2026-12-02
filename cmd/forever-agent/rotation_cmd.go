package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/pjerra/forever-agent/internal/brain"
	"github.com/pjerra/forever-agent/internal/foreverspells"
)

const rotationUsage = "usage: forever-agent rotation list\n" +
	"       forever-agent rotation show [--level N] [--forever | --spells DIR] <name|file.json>\n" +
	"       forever-agent rotation check [--forever | --spells DIR] <file.json>...\n" +
	"  list: the built-in rotations (README \"Rotations as data\"); show: a rotation's priority list, with the rank cast at level N;\n" +
	"  check: read rotation files and check them against the spell data (names, levels, auras, conditions). It reads nothing but the files.\n" +
	"  Without --forever or --spells the Turtle spell data is checked; --forever is the Forever data this build carries, --spells the\n" +
	"  Forever data in DIR (spells.tsv and names.tsv(.gz)). Put flags before the file names; -- ends them."

// rotationCmd lists, shows and checks rotation files. It sends nothing and logs nothing in.
func rotationCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, rotationUsage)
		return exitUsage
	}
	switch args[0] {
	case "list":
		for _, n := range brain.RotationNames() {
			r, _ := brain.RotationNamed(n)
			fmt.Fprintf(stdout, "%-18s %-8s %-11s replaces %s\n", r.Name, r.Class, r.Spec, strings.Join(r.Replaces, ", "))
		}
		return exitOK
	case "show":
		fs := flag.NewFlagSet("rotation show", flag.ContinueOnError)
		fs.SetOutput(stderr)
		level := fs.Int("level", 0, "show the rank cast at this character level")
		var data rotationData
		data.flags(fs)
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 1 {
			fmt.Fprintln(stderr, rotationUsage)
			return exitUsage
		}
		src, err := data.source()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		r, err := loadRotationArg(fs.Arg(0), src)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		fmt.Fprint(stdout, r.DescribeWith(src, *level))
		return exitOK
	case "check":
		fs := flag.NewFlagSet("rotation check", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var data rotationData
		data.flags(fs)
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() == 0 {
			fmt.Fprintln(stderr, rotationUsage)
			return exitUsage
		}
		src, err := data.source()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return exitUsage
		}
		bad := 0
		for _, path := range fs.Args() {
			body, err := os.ReadFile(path)
			if err == nil {
				_, err = brain.ParseRotationWith(body, src)
			}
			if err != nil {
				fmt.Fprintf(stderr, "%s: %v\n", path, err)
				bad++
				continue
			}
			fmt.Fprintf(stdout, "%s: ok\n", path)
		}
		if bad > 0 {
			return exitUsage
		}
		return exitOK
	}
	fmt.Fprintln(stderr, rotationUsage)
	return exitUsage
}

// rotationData are the spell-data flags of rotation show and check.
type rotationData struct {
	forever bool
	spells  string
}

func (o *rotationData) flags(fs *flag.FlagSet) {
	fs.BoolVar(&o.forever, "forever", false, "check against the Forever spell data this build carries")
	fs.StringVar(&o.spells, "spells", "", "check against the Forever spell data in this directory (spells.tsv and names.tsv(.gz))")
}

// source is the spell data the flags name: nil for the Turtle table, a source over the Forever
// table with --forever (the embedded data) or --spells (the files of that directory).
func (o rotationData) source() (brain.SpellSource, error) {
	if o.spells != "" {
		t, err := foreverspells.Load(os.DirFS(o.spells))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", o.spells, err)
		}
		return foreverSpells{t}, nil
	}
	if !o.forever {
		return nil, nil
	}
	t := foreverspells.Default()
	if !t.Loaded() {
		return nil, errors.New("no Forever spell data in this build; pass --spells")
	}
	return foreverSpells{t}, nil
}

// foreverSpells is a brain.SpellSource over the Forever spell table: the class word and the stored
// rank the Forever data carries are what the checks read. The table's v1 columns already hold both;
// once the richer Forever data lands (cost, cast time, range, effects, flags) the same source can
// also refuse a spell that cannot be cast, and the brain's own spell lookups can move onto it.
type foreverSpells struct{ t *foreverspells.Table }

func (f foreverSpells) Name(id uint32) string { return f.t.Name(id) }

func (f foreverSpells) IDsByName(name string) []uint32 { return f.t.IDsByName(name) }

func (f foreverSpells) Lookup(id uint32) (brain.SpellRow, bool) {
	s, ok := f.t.Lookup(id)
	return brain.SpellRow{Rank: int(s.Rank), Level: int(s.Level), Class: s.Class}, ok
}

// loadRotationArg is a built-in rotation by name, or a file when the argument ends in .json (read, not registered).
func loadRotationArg(arg string, src brain.SpellSource) (*brain.Rotation, error) {
	if !strings.HasSuffix(arg, ".json") {
		return brain.RotationNamed(arg)
	}
	data, err := os.ReadFile(arg)
	if err != nil {
		return nil, err
	}
	return brain.ParseRotationWith(data, src)
}
