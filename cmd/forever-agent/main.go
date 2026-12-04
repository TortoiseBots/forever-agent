// Command forever-agent is a headless WoW 1.12 / Tortoise 1.18.1 client for bot tests.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const version = "0.1.0"

// Exit codes; the Python wrapper and shell scripts branch on them.
const (
	exitOK           = 0
	exitUsage        = 2 // bad flags, arguments or settings file
	exitAuth         = 3 // realmd rejected the login
	exitRealm        = 4 // realm missing or offline
	exitWorld        = 5 // world server rejected the session or the character
	exitDisconnected = 6 // the server closed the connection
	exitScrub        = 7 // scrub-check found a secret in a capture
	// exitLogoutRefused: the server still refused the logout (in combat) when the retries
	// ran out; the agent closed the socket and the character may stay in world.
	exitLogoutRefused = 8
	// exitFleet (fleet.go) is 9: a fleet child failed or the fleet never got into world.
	// exitLogoutIncomplete: a logout ended without one: the server never answered, or the
	// socket died before the server accepted it. The character may stay in world for a while.
	exitLogoutIncomplete = 10
	// exitDead: fight-check's character died during the run. Nothing was sent for the corpse but
	// the logout, so the fight never happened and the caller must not read the run as a kill.
	exitDead = 11
	// exitAmbiguous: loot-check and object-use found several game objects of one entry in range and
	// none was named with --at. No use was sent; the candidates are listed, so a script can tell a
	// refusal from a use and retry with --at.
	exitAmbiguous = 12
)

func main() {
	code := run(signalContext(), os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(code)
}

// signalContext ends on the first Ctrl-C, SIGTERM or SIGHUP and then hands both signals back to
// the default action, so a second Ctrl-C ends the process at once, even while a logout
// is being retried (review I1). The handler is stopped before the context ends.
func signalContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	c := make(chan os.Signal, 1)
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// SIGHUP: the terminal closed. Under nohup it is ignored on purpose, and Notify would
	// undo that.
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	signal.Notify(c, sigs...)
	go func() {
		<-c
		signal.Stop(c)
		cancel()
	}()
	return ctx
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "login":
		return loginCmd(ctx, args[1:], stdout, stderr)
	case "fleet":
		return fleetCmd(ctx, args[1:], stdout, stderr)
	case "scrub-check":
		return scrubCmd(args[1:], stdout, stderr)
	case "capture":
		return captureCmd(args[1:], stdout, stderr)
	case "map":
		return mapCmd(args[1:], stdout, stderr)
	case "tune-diff":
		return tuneDiffCmd(args[1:], stdout, stderr)
	case "capture-stats":
		return statsCmd(args[1:], stdout, stderr)
	case "trace-score":
		return traceScoreCmd(args[1:], stdout, stderr)
	case "fight-score":
		return fightScoreCmd(args[1:], stdout, stderr)
	case "pulltest":
		return pulltestCmd(args[1:], stdout, stderr)
	case "rotation":
		return rotationCmd(args[1:], stdout, stderr)
	case "dashboard":
		return dashboardCmd(ctx, args[1:], stdout, stderr)
	case "dashboard-replay":
		return dashboardReplayCmd(ctx, args[1:], stdout, stderr)
	case "minimap-extract":
		return minimapCmd(args[1:], stdout, stderr)
	case "mapart-bake":
		return mapartBakeCmd(ctx, args[1:], stdout, stderr)
	case "casc-cat":
		return cascCatCmd(args[1:], stdout, stderr)
	case "plan-export":
		return planExportCmd(args[1:], stdout, stderr)
	case "plan-check":
		return planCheckCmd(args[1:], stdout, stderr)
	case "plan-probe":
		return planProbeCmd(args[1:], stdout, stderr)
	case "plan-scout":
		return planScoutCmd(ctx, args[1:], stdout, stderr)
	case "path-check":
		return pathCheckCmd(args[1:], stdout, stderr)
	case "patrol-record":
		return patrolRecordCmd(ctx, args[1:], stdout, stderr)
	case "trash-check":
		return trashCheckCmd(args[1:], stdout, stderr)
	case "stage-check":
		return stageCheckCmd(args[1:], stdout, stderr)
	case "scenario":
		return scenarioCmd(ctx, args[1:], stdout, stderr)
	case "route-oracle":
		return routeOracleCmd(args[1:], stdout, stderr)
	case "route-edits":
		return routeEditsCmd(ctx, args[1:], stdout, stderr)
	case "lease":
		return leaseCmd(args[1:], stdout, stderr)
	case "slot":
		if len(args) > 1 && args[1] == "setup" {
			return slotSetupCmd(args[2:], stdout, stderr)
		}
		usage(stderr)
		return exitUsage
	case "teardown":
		return teardownCmd(args[1:], stdout, stderr)
	case "rpc":
		return rpcCmd(args[1:], stdout, stderr)
	case "raid-walk":
		return raidWalkCmd(ctx, args[1:], stdout, stderr)
	case "raid-autopilot":
		return raidAutopilotCmd(ctx, args[1:], stdout, stderr)
	case "walk-preflight":
		return walkPreflightCmd(ctx, args[1:], stdout, stderr)
	case "trials":
		return trialsCmd(ctx, args[1:], stdout, stderr)
	case "decisions":
		return decisionsCmd(ctx, args[1:], stdout, stderr)
	case "plan-diff":
		return planDiffCmd(args[1:], stdout, stderr)
	case "plan-list":
		return planListCmd(args[1:], stdout, stderr)
	case "raid-suite":
		return raidSuiteCmd(ctx, args[1:], stdout, stderr)
	case "forever":
		return foreverCmd(ctx, args[1:], stdout, stderr)
	case "bughunt":
		return bughuntCmd(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, "forever-agent", version)
		return exitOK
	default:
		usage(stderr)
		return exitUsage
	}
}

// usageText is the help. usage marks the Turtle-only lines from commandScopes,
// so a command's scope and its help text cannot disagree.
const usageText = `usage:
  forever-agent login [--config FILE] [--capture FILE] [--stay DURATION] [--rpc ADDR] [--reconnect N] [--tune FILE] [--pid-file FILE] [<account>] <character>
  forever-agent fleet --config FILE [--settings FILE] [--stagger DURATION] [--wait DURATION] [--reconnect N] [--stop-on-failure]
  forever-agent fleet --forever --config FILE --slots FILE [--server NAME] [--stagger DURATION] [--wait DURATION] [--stop-on-failure]
  forever-agent scrub-check [--config FILE] <capture>...
  forever-agent capture-stats <capture>
  forever-agent map [--capture FILE] [--events FILE] [--report FILE] [--botwatch FILE] [--plan FILE] [--out run.svg] [--html] [--force] [--mmaps DIR] [--map N] [--box x0,y0,x1,y1] [--from RFC3339] [--to RFC3339] [--floors auto|off|z,z]
  forever-agent capture events [--from RFC3339] [--to RFC3339] [--kinds a,b] [--out FILE [--force]] <capture>
  forever-agent tune-diff <trace.jsonl>
  forever-agent trace-score [--json] [--summary] [--set check=threshold]... <trace.jsonl>...
  forever-agent fight-score [--json] [--mt NAME] [--ot A,B] [--set spell_oracle=SECONDS|forever] <combat-fight.json>...
  forever-agent pulltest [--json] <result.json> | --compare <a.json> <b.json>
  forever-agent rotation list | show [--level N] [--forever | --spells DIR] <name|file> | check [--forever | --spells DIR] <file>...
  forever-agent dashboard [--listen 127.0.0.1:8790] [--agents auto|<rpc,...>] [--tests-dir DIR] [--traces-dir DIR] [--plans-dir DIR[,DIR]] [--edit --mmaps-dir DIR]
  forever-agent dashboard-replay <recording-dir|file.jsonl> [--to host:port] [--speed N] [--max-gap D] [--loop] [--dry-run] [--i-know] | convert <api-dump-dir> [--out <dir>]
  forever-agent minimap-extract --client DIR|--forever (--client DIR | --casc DIR [--product P]) --db2 DIR --out DIR [--maps 70,209|all-instances] [--mmaps DIR] [--wmo-block-yards Y] [--list]
  forever-agent minimap-extract --forever --casc DIR --db2 DIR --maps ID --wmo-probe
  forever-agent casc-cat --install DIR [--product P] --fdid N --out FILE
  forever-agent mapart-bake --casc DIR [--product wowf] --db2 DIR --out DIR --maps 0,1 [--check] [--verbose]
  forever-agent plan-export [--dir dungeons] [--allow-draft] [--drop-companions-loot] [--carrier-chests] [--skip-legs NAME,...] [--with-optional NAME,...] [--with-legs NAME,...] [--mmaps DIR] [--rev SHA] [--stamp YYYYMMDDHHMMSS] [--force] --out FILE|DIR (<plan>... | --all-live)
  forever-agent plan-export --forever [--report] [--dir dungeons] [--mmaps DIR] [--stamp YYYYMMDDHHMMSS] [--force] --out DIR|FILE (<plan>... | --all-live)
  forever-agent plan-check [--dir dungeons] --mmaps DIR [--from-leg N [--from-pull-group N]] [--spawns DIR] [--forever [--spawns FILE]] [--json] <plan>...
  forever-agent path-check --mmaps DIR --map N x y z x y z [--json]
  forever-agent patrol-record <slot-dir> --map M --area x,y,r [--z Z] --minutes N [--sample-ms 1000] [--out FILE] [--spawns DIR] [--mmaps DIR] [--entries e1,e2]
  forever-agent plan-probe [--dir dungeons] [--sql FILE [--plan NAME]] --mmaps DIR [--json] [--out DIR] [--from-step N] [<plan>|<path.json>] | forever-agent plan-probe --forever --sql FILE [--plan NAME] --mmaps DIR --spawns FILE [--json] [--out DIR] [--from-step N]
  forever-agent plan-scout <plan> [--dir dungeons] [--sql FILE] [--mmaps DIR] [--spawns DIR] [--from LEG] [--until LEG] [--out DIR] [--json] [--fix-out FILE] [--fail-on fail|warn] [--live <server>|--forever --live --slot DIR] [--slots FILE] [--forever [--parent MAP=PARENT]]

  forever-agent raid-walk <plan> [--server m910q] [--slot N] [--holder NAME] [--dir DIR] [--sql FILE] [--until boss|none|step N|leg L] [--from leg L|step N] [--speed X] [--hires FILE] [--enter auto|near|tele] [--hold-minutes M] [--max-run-minutes 90] [--paused-wait 10m] [--auto-resume K] [--reset-wait 5m] [--wipe-resume K] [--wipe-end fast] [--wipe-rest 10m] [--revive-at-raid=false] [--patrols FILE] [--out DIR] [--dash-url URL] [--dash-user TADASH] [--dash-pass-file PATH] [--dash-insecure-http] [--decisions on|off] [--decisions-max-mib N] [--mmaps DIR] [--slots FILE] [--binary PATH] [--instance-cap-per-account N] [--reuse-instance] [--dry-run]
  forever-agent walk-preflight [--server NAME]... [--binary PATH] [--json] <walk-dir>
  forever-agent decisions pull --dash-url URL --dash-user U --dash-pass-file FILE [--dash-insecure-http] --commander C [--since T] [--until T] --out DIR [--max-mib N]
  forever-agent decisions pull (--leader NAME | --run ID) --out DIR [--since-seq N] [--limit N] [--rest host:port --rpc host:port --ca FILE] --account EMAIL --character NAME
  forever-agent plan-diff <old> <new> [--plan NAME] [--json] [--out DIR] [--svg FILE] [--minimaps DIR] [--picture worldmap|minimap|navmesh|none] [--fail-on-change]
  forever-agent plan-list [--dir dungeons] [--json]
  forever-agent raid-autopilot [--foreground] [--binary PATH] [--poll D] [--stall D] [--settle D] [--status-every D] [--instance-cap-per-account N] [--dry-run] <walk-dir>
  forever-agent raid-autopilot --forever [--slots FILE] [--dry-run] <walk-dir>
  forever-agent raid-suite (--suite FILE | --dir DIR) --history DIR [--server m910q] [--slot N] [--only p1,p2] [--speed X] [--gap 60s] [--out DIR] [--dash-url URL] [--dash-user U] [--dash-pass-file PATH] [--dash-insecure-http] [--mmaps DIR] [--slots FILE] [--binary PATH] [--compare-only] [--dry-run] [--json]
  forever-agent trash-check [--dir dungeons] [--sql FILE [--plan NAME]] [--spawns DIR] [--patrols FILE]... [--mmaps DIR] [--level N] [--spread YD] [--aggro-rate R] [--assist-yd 10] [--json] [--out DIR] [--dash-out FILE] [--fail-on danger|patrol|any] [<plan>|<path.json>] | forever-agent trash-check --forever --sql FILE [--plan NAME] --spawns FILE [--patrols FILE]... [--mmaps DIR] [--level N] [--json] [--out DIR] [--fail-on danger|patrol|any]
  forever-agent stage-check [--dir dungeons] --mmaps DIR [--cleared-through LEG] [--server-steps N] [--json] <plan> <leg> | forever-agent stage-check --forever --mmaps DIR --sql FILE [--plan NAME] [--cleared-through LEG] [--json] <plan> <leg>
  forever-agent scenario check [--var NAME=VALUE]... <file>
  forever-agent scenario run [--out DIR] [--force] [--quiet] [--var NAME=VALUE]... [--session NAME=ADDR[@TOKENFILE]]... <file>
  forever-agent scenario norm <file> <dir>
  forever-agent lease acquire <server> (--slot ID | --any) --holder NAME [--ttl MIN] | renew <server> <slot> --holder NAME --lease-id ID [--ttl MIN] | release <server> <slot> --holder NAME [--lease-id ID] [--force] | list [<server>] [--json] | reap [--dry-run]   [--slots FILE]
  forever-agent slot setup <server> <slot> --holder NAME [--dir DIR] [--binary PATH] [--dungeons-dir DIR] [--character NAME] [--slots FILE]
  forever-agent slot setup --forever <server> <slot> --holder NAME [--dir DIR] [--binary PATH] [--dungeons-dir DIR] [--character NAME] [--slots FILE]
  forever-agent teardown [--keep-lease] [--release-anyway] [--gm off|on|keep] [--dry-run] [--json] [--slots FILE] <dir>
  forever-agent rpc [--timeout DUR] [--raw] <dir> <method> [<params-json>|-]
  forever-agent trials score <run-dir> | report <run-dir> | compare <run-dir> --baseline <dir> | realism --snapshot FILE [--baseline FILE] [--json] | leftovers --server S [--slots F] [--dir SERVE] [CHARACTER...]
  forever-agent route-oracle --plans DIR --mmaps DIR --out DIR [--plan NAME]...
  forever-agent route-edits list [--edit-dir DIR] [--json] [<plan>] | export [--edit-dir DIR] [--config-dir DIR] --to DIR <plan> [vN|latest] | promote [--edit-dir DIR] --worktree PATH <plan> vN
  forever-agent forever login-check [--rest host:port] [--rpc host:port] [--ca FILE] [--server-name NAME] [--build N] --account EMAIL
  forever-agent forever spell-diff [--json] [--min-active 30] [--fail-unknown] [--oracle DIR] [--spells DIR] <before> <after>
  forever-agent forever bot-snapshot --dir DIR [--bots NAME,...] [--wait MS] [--out FILE]
  forever-agent bughunt [--rules LIST] [--names F] [--dispel F] [--baseline DIR] --out DIR INPUT...
  forever-agent version`

func usage(w io.Writer) {
	for _, line := range strings.Split(usageText, "\n") {
		fmt.Fprintln(w, markScope(line))
	}
}
