package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pjerra/forever-agent/internal/trials/pyjson"
	"github.com/pjerra/forever-agent/internal/trials/report"
	"github.com/pjerra/forever-agent/internal/trials/scenario"
	"github.com/pjerra/forever-agent/internal/trials/score"
)

const trialsUsage = "usage: forever-agent trials <command> [args]\n" +
	"  score <run dir> [--player-data] [--class-rules]\n" +
	"                                     score a finished run: verdicts.json, trial.json, card.md, card.json\n" +
	"  report <run dir>                   re-render card.md/card.json from the run's trial.json and print the card\n" +
	"  compare <run dir> --baseline <dir> before/after table with Fisher's exact p (reads both card.json)\n" +
	"  validate [files...]                validate trial files (default: the embedded set)\n" +
	"  run --slots F --server S [--slot ID|--any] [--repeats N] --out DIR [--dry SCRIPT] TRIAL...\n" +
	"  leftovers --server S [--slots F] [--dir SERVE] [--state-dir DIR] [--json] [CHARACTER...]\n" +
	"                                     read-only: the bench items a bench character still holds (records, live dump)\n" +
	"  cleanup <run dir>                  replay the ledger: kill summons, clear auras, free bots\n" +
	"  sweep --classes LIST --slots F --server S [--repeats N] --out DIR [TRIAL...]\n" +
	"                                     class sweep, tanks first, one card each plus sweep.md\n" +
	"  forever-data-check --slots F --server S [--scratch NAME] [--out FILE] [--dir RUNDIR] [--allow-unknown]\n" +
	"                                     ask the live server every spell, item and mob entry the trials name\n" +
	"  realism --snapshot FILE [--baseline FILE] [--json]\n" +
	"                                     judge a bot snapshot against the player data, per bot and per spec\n" +
	"\n" +
	"score's --player-data also judges the bots against the aotc.gg player data (gear fits the spec, talents imply spells);\n" +
	"score's --class-rules also judges the party's healer assignment from the recording"

// trialsCmd dispatches the scoring half of the Python trials bench, ported into
// internal/trials. It reads a run folder as the Python tool writes it and never runs a trial.
func trialsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	switch args[0] {
	case "score":
		return trialsScore(args[1:], stdout, stderr)
	case "report":
		return trialsReport(args[1:], stdout, stderr)
	case "compare":
		return trialsCompare(args[1:], stdout, stderr)
	case "validate":
		return trialsValidate(args[1:], stdout, stderr)
	case "run":
		return trialsRunCmd(ctx, args[1:], stdout, stderr)
	case "leftovers":
		return trialsLeftoversCmd(ctx, args[1:], stdout, stderr)
	case "cleanup":
		return trialsCleanupCmd(args[1:], stdout, stderr)
	case "sweep":
		return trialsSweepCmd(ctx, args[1:], stdout, stderr)
	case "forever-data-check":
		return trialsDataCheckCmd(ctx, args[1:], stdout, stderr)
	case "realism":
		return trialsRealismCmd(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, trialsUsage)
		return exitOK
	}
	fmt.Fprintln(stderr, trialsUsage)
	return exitUsage
}

// trialsScore is the Python `trials.py score <run-dir>`: it scores the run, writes the
// verdicts and the card, and prints the FAIL/INVALID counts with the same exit codes
// (1 for any FAIL, 3 for any INVALID).
func trialsScore(args []string, stdout, stderr io.Writer) int {
	// The flag must be known to splitPositionals' set too, so `trials score --player-data <run>`
	// does not take the run dir for the flag's value.
	pre := flag.NewFlagSet("trials score", flag.ContinueOnError)
	pre.Bool("player-data", false, "")
	pre.Bool("class-rules", false, "")
	pos, rest := splitPositionals(pre, args, 1)
	fs := flag.NewFlagSet("trials score", flag.ContinueOnError)
	fs.SetOutput(stderr)
	playerData := fs.Bool("player-data", false,
		"also score the bots against the aotc.gg player data (gear fits the spec, talents imply spells)")
	classRules := fs.Bool("class-rules", false,
		"also judge the party's healer assignment from the recording")
	if err := fs.Parse(rest); err != nil {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	if len(pos) != 1 || fs.NArg() != 0 {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	runDir, err := filepath.Abs(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "trials score: %v\n", err)
		return exitUsage
	}
	runTrials, err := score.ScoreRunWith(runDir, score.Options{PlayerData: *playerData, ClassRules: *classRules})
	if err != nil {
		// The Python bench lets the exception escape: exit 1, no verdict.
		fmt.Fprintf(stderr, "trials score: %v\n", err)
		return 1
	}
	nFail, nInvalid := 0, 0
	for _, trial := range runTrials {
		verdicts, _ := pyjson.List(trial["verdicts"])
		for _, rowVal := range verdicts {
			row, ok := pyjson.Object(rowVal)
			if !ok {
				continue
			}
			switch pyjson.Str(row["verdict"]) {
			case "FAIL":
				nFail++
			case "INVALID":
				nInvalid++
			}
		}
	}
	fmt.Fprintf(stdout, "scored %s: %d FAIL, %d INVALID\n", pos[0], nFail, nInvalid)
	if *playerData {
		// The player-data rules are bench readings, not part of the trial verdict: they are counted
		// apart and never change the exit code.
		pFail, pInconclusive, pPass := 0, 0, 0
		for _, trial := range runTrials {
			rows, _ := pyjson.List(trial["player_data"])
			for _, rowVal := range rows {
				row, ok := pyjson.Object(rowVal)
				if !ok {
					continue
				}
				switch pyjson.Str(row["verdict"]) {
				case "FAIL":
					pFail++
				case "INCONCLUSIVE":
					pInconclusive++
				case "PASS":
					pPass++
				}
			}
		}
		fmt.Fprintf(stdout, "player data (aotc.gg): %d PASS, %d FAIL, %d INCONCLUSIVE\n", pPass, pFail, pInconclusive)
	}
	if *classRules {
		// The class rules are bench readings too: counted apart, never changing the exit code.
		cFail, cInconclusive, cPass := 0, 0, 0
		for _, trial := range runTrials {
			rows, _ := pyjson.List(trial["class_rules"])
			for _, rowVal := range rows {
				row, ok := pyjson.Object(rowVal)
				if !ok {
					continue
				}
				switch pyjson.Str(row["verdict"]) {
				case "FAIL":
					cFail++
				case "INCONCLUSIVE":
					cInconclusive++
				case "PASS":
					cPass++
				}
			}
		}
		fmt.Fprintf(stdout, "class rules: %d PASS, %d FAIL, %d INCONCLUSIVE\n", cPass, cFail, cInconclusive)
	}
	if nFail > 0 {
		return 1
	}
	if nInvalid > 0 {
		return 3
	}
	return exitOK
}

// trialsValidate is the Python `trials.py validate`: schema errors per file plus the id ==
// file stem and duplicate rule id checks across the whole set.
func trialsValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("trials validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	files := fs.Args()
	if len(files) == 0 {
		files = scenario.TrialFiles()
		if len(files) == 0 {
			// Python's cmd_validate falls back to the _fixtures set.
			files = scenario.FixtureFiles()
		}
	}
	text, code, err := scenario.ValidateOutput(files)
	fmt.Fprint(stdout, text)
	if err != nil {
		// cmd_validate lets the exception escape: exit 1, the files before it printed.
		fmt.Fprintf(stderr, "trials validate: %v\n", err)
		return 1
	}
	return code
}

// trialsReport re-renders the card of an already scored run from its trial.json files and
// prints the Markdown card. The Python tool has no such subcommand (its `score` writes the
// card); this one is the same write_card over the stored verdicts, without re-scoring.
func trialsReport(args []string, stdout, stderr io.Writer) int {
	pos, rest := splitPositionals(flag.NewFlagSet("trials report", flag.ContinueOnError), args, 1)
	fs := flag.NewFlagSet("trials report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(rest); err != nil {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	if len(pos) != 1 || fs.NArg() != 0 {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	runDir, err := filepath.Abs(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "trials report: %v\n", err)
		return exitUsage
	}
	var runTrials []map[string]any
	runDoc := map[string]any{}
	if doc, err := pyjson.UnmarshalFile(filepath.Join(runDir, "RUN.json")); err == nil {
		runDoc = pyjson.ObjectOrEmpty(doc)
	}
	trials, _ := pyjson.List(runDoc["trials"])
	for _, tidVal := range trials {
		tid := pyjson.Str(tidVal)
		doc, err := pyjson.UnmarshalFile(filepath.Join(runDir, tid, "trial.json"))
		if err != nil {
			continue
		}
		runTrials = append(runTrials, pyjson.ObjectOrEmpty(doc))
	}
	if _, err := report.WriteCard(runDir, runTrials); err != nil {
		fmt.Fprintf(stderr, "trials report: %v\n", err)
		return 1
	}
	card, err := report.CardMD(runDir)
	if err != nil {
		fmt.Fprintf(stderr, "trials report: %v\n", err)
		return exitUsage
	}
	fmt.Fprint(stdout, card)
	return exitOK
}

// trialsCompare is the Python `trials.py compare <run-dir> --baseline <dir>`.
func trialsCompare(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("trials compare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	baseline := fs.String("baseline", "", "the before run dir (required)")
	pos, rest := splitPositionals(fs, args, 1)
	if err := fs.Parse(rest); err != nil {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	if len(pos) != 1 || *baseline == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, trialsUsage)
		return exitUsage
	}
	runDir, err := filepath.Abs(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "trials compare: %v\n", err)
		return exitUsage
	}
	baseDir, err := filepath.Abs(*baseline)
	if err != nil {
		fmt.Fprintf(stderr, "trials compare: %v\n", err)
		return exitUsage
	}
	if _, err := os.Stat(runDir); err != nil {
		fmt.Fprintf(stderr, "trials compare: %v\n", err)
		return exitUsage
	}
	rows := report.Compare(runDir, baseDir)
	fmt.Fprint(stdout, report.RenderCompare(rows))
	return exitOK
}
