#!/usr/bin/env python3
"""Generate the Go test's plan-match cases from the server module's own matcher test table.

The Go package holds a copy of the module's MatchPlanUnits rule as its oracle (the module is C++, and cannot be
called from this repository). That copy can drift from the rule. This tool reads the module's table
(tools/test_forever_plan_match.cpp: MatcherOrder, PatrolTakesAFreeSpawn, PatrolNeverTakesAnotherMembersSpawn,
PatrolOfAnotherStepOrEntryDoesNotShare, OptionalAndTally), computes a hash of each function, and writes the cases in
the table to internal/planexport/testdata/plan_match_cases.json. The Go test runs exactly those cases.

  planmatchgen.py --cpp PATH --out FILE        write the case file
  planmatchgen.py --cpp PATH --check FILE      fail when the file's cases or hashes are out of date

Regenerate after the module's table changes: the new cases then fail the Go test until the Go copy follows the rule.
"""
import argparse
import hashlib
import json
import re
import sys

MATCHER_FUNCTIONS = [
    "MatcherOrder",
    "PatrolTakesAFreeSpawn",
    "PatrolNeverTakesAnotherMembersSpawn",
    "PatrolOfAnotherStepOrEntryDoesNotShare",
    "OptionalAndTally",
]
RESULT = {"Matched": "matched", "Near": "near", "Missing": "missing"}


def strip_comments(src):
    src = re.sub(r"/\*.*?\*/", "", src, flags=re.S)
    return re.sub(r"//[^\n]*", "", src)


def functions(src):
    out = {}
    for m in re.finditer(r"static\s+void\s+(\w+)\s*\(\s*\)\s*\{", src):
        depth = 0
        for j in range(m.end() - 1, len(src)):
            if src[j] == "{":
                depth += 1
            elif src[j] == "}":
                depth -= 1
                if depth == 0:
                    out[m.group(1)] = src[m.start():j + 1]
                    break
    return out


def split_top(s, sep=","):
    parts, depth, cur = [], 0, ""
    for ch in s:
        if ch in "{([":
            depth += 1
        elif ch in "})]":
            depth -= 1
        if ch == sep and depth == 0:
            parts.append(cur.strip())
            cur = ""
            continue
        cur += ch
    if cur.strip():
        parts.append(cur.strip())
    return parts


def find_call(s, at):
    """s[at:] starts at '('; return (the inner args, the index after the closing paren)."""
    depth = 0
    for i in range(at, len(s)):
        if s[i] == "(":
            depth += 1
        elif s[i] == ")":
            depth -= 1
            if depth == 0:
                return s[at + 1:i], i + 1
    raise SystemExit("unbalanced call: %r" % s[at:])


def parse_match_args(args):
    parts = split_top(args)
    if len(parts) != 2:
        raise SystemExit("MatchPlanUnits takes rows and a lookup: %r" % args)
    m = re.match(r"^Lookup\(\s*(\w+)\s*\)$", parts[1].strip())
    if not m:
        raise SystemExit("MatchPlanUnits' second argument is not Lookup(...): %r" % parts[1])
    return parts[0].strip(), m.group(1)


def new_case(name, module_case, spawns, rows):
    return {
        "name": name,
        "module_case": module_case,
        "spawns": spawns,
        "rows": [dict(r) for r in rows],
        "want": [{"leg": r["leg"], "seq": r["seq"], "idx": r["idx"], "state": None, "spawn": None, "optional": None} for r in rows],
        "tally": {},
    }


def statements(body):
    depth, cur = 0, ""
    for ch in body[body.index("{") + 1:]:
        if ch in "{([":
            depth += 1
        elif ch in "})]":
            depth -= 1
        cur += ch
        if ch == ";" and depth == 0:
            yield cur[:-1].strip()
            cur = ""


def num(s):
    s = s.strip().rstrip("fF")
    v = float(s)
    return int(v) if v.is_integer() else v


def parse_spawns(inner):
    spawns = []
    for group in split_top(inner):
        group = group.strip().lstrip("{").rstrip("}")
        entry, rest = split_top(group)
        entry = int(num(entry))
        rest = rest.strip().lstrip("{").rstrip("}")
        for pt in split_top(rest):
            pt = pt.strip().lstrip("{").rstrip("}")
            guid, x, y, z = [num(v) for v in split_top(pt)]
            spawns.append({"guid": int(guid), "entry": entry, "x": x, "y": y, "z": z})
    return spawns


ROW_RE = re.compile(r"^Row\((.*)\)$", re.S)


def parse_row(expr):
    m = ROW_RE.match(expr.strip())
    if not m:
        raise SystemExit("unrecognized row expression: %r" % expr)
    leg, seq, idx, entry, x, y, z, role = split_top(m.group(1))
    return {
        "leg": int(num(leg)), "seq": int(num(seq)), "idx": int(num(idx)),
        "entry": int(num(entry)), "x": num(x), "y": num(y), "z": num(z),
        "role": role.strip().strip('"'),
    }


def parse_rows(expr):
    expr = expr.strip()
    if expr.startswith("{"):
        expr = expr.lstrip("{").rstrip("}")
    return [parse_row(p) for p in split_top(expr)]


MATCH_RE = re.compile(
    r"(?:(?:PlanCheck\s+)?(\w+)\s*=\s*)?MatchPlanUnits\(\s*(\{[^)]*\}|\w+)\s*,\s*Lookup\(\s*(\w+)\s*\)\s*\)",
    re.S)


def parse_conjunct(text):
    """Return (case_var, kind, args) for one CHECK conjunct, or None when it is not a case expectation."""
    text = text.strip()
    optional_neg = text.startswith("!")
    if optional_neg:
        text = text[1:].strip()
    m = re.match(r"^At\(\s*(<\w+ inline \d+>|\w+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*\)\.(result|spawnId|optional)\s*(?:==\s*(.+))?$", text)
    if m:
        var, leg, seq, idx, field, want = m.groups()
        if field == "optional":
            return var, "optional", (int(leg), int(seq), int(idx), not optional_neg)
        want = want.strip()
        if field == "result":
            want = want.removeprefix("UnitResult::")
            return var, "state", (int(leg), int(seq), int(idx), RESULT[want])
        return var, "spawn", (int(leg), int(seq), int(idx), int(num(want)))
    m = re.match(r"^(\w+)\.(matchedCount|missingCount|optionalCount|steps|stepsOk|stepsShort)\s*==\s*(\d+)$", text)
    if m:
        return m.group(1), "tally", (m.group(2), int(m.group(3)))
    m = re.match(r"^(\w+)\.units\.size\(\)\s*==\s*(\w+)\.units\.size\(\)$", text)
    if m:
        return m.group(1), "same", m.group(2)
    m = re.match(r"^(\w+)\.units\[0\]\.spawnId\s*==\s*(\w+)\.units\[0\]\.spawnId$", text)
    if m:
        return m.group(1), "same", m.group(2)
    raise SystemExit("unrecognized CHECK conjunct: %r" % text)


def split_conjuncts(expr):
    return [p for p in split_top(expr, "&") if p.strip() and p.strip() != "&"]


def parse_function(name, body):
    spawns_by_name, rows_by_name, case_by_var = {}, {}, {}
    cases = []
    for st in statements(body):
        if not st:
            continue
        m = re.match(r"^Spawns\s+(\w+)\s*\{(.*)\}$", st, re.S)
        if m:
            spawns_by_name[m.group(1)] = parse_spawns(m.group(2))
            continue
        m = re.match(r"^std::vector<StepUnit>\s+(\w+)\s*\{(.*)\}$", st, re.S)
        if m:
            rows_by_name[m.group(1)] = parse_rows(m.group(2))
            continue
        m = re.match(r"^(\w+)\s*=\s*\{(.*)\}$", st, re.S)
        if m and m.group(1) in rows_by_name:
            rows_by_name[m.group(1)] = parse_rows(m.group(2))
            continue
        m = re.match(r"^(\w+)\[(\d+)\]\s*=\s*(Row\(.*\))$", st, re.S)
        if m:
            rows_by_name[m.group(1)][int(m.group(2))] = parse_row(m.group(3))
            continue
        if "MatchPlanUnits(" in st and not st.startswith("CHECK"):
            at = st.index("MatchPlanUnits(") + len("MatchPlanUnits")
            args, _ = find_call(st, at)
            rows_arg, spawns_arg = parse_match_args(args)
            rows = parse_rows(rows_arg) if rows_arg.startswith("{") else rows_by_name[rows_arg]
            pre = st[:st.index("MatchPlanUnits(")].strip()
            m = re.match(r"^(?:PlanCheck\s+)?(\w+)\s*=$", pre)
            var = m.group(1) if m else "<%s inline %d>" % (name, len(cases))
            case = new_case("%s: %s" % (name, pre or "inline call"), name, spawns_by_name[spawns_arg], rows)
            cases.append(case)
            case_by_var[var] = case
            continue
        m = re.match(r"^CHECK\((.*)\)$", st, re.S)
        if m:
            for conj in split_conjuncts(m.group(1)):
                if "MatchPlanUnits(" in conj:
                    at = conj.index("MatchPlanUnits(") + len("MatchPlanUnits")
                    args, end = find_call(conj, at)
                    rows_arg, spawns_arg = parse_match_args(args)
                    rows = parse_rows(rows_arg) if rows_arg.startswith("{") else rows_by_name[rows_arg]
                    var = "<%s inline %d>" % (name, len(cases))
                    case = new_case("%s: inline call" % name, name, spawns_by_name[spawns_arg], rows)
                    cases.append(case)
                    case_by_var[var] = case
                    conj = conj[:conj.index("MatchPlanUnits(")] + var + conj[end:]
                var, kind, args = parse_conjunct(conj)
                case = case_by_var[var]
                if kind == "state":
                    leg, seq, idx, state = args
                    want_row(case, leg, seq, idx)["state"] = state
                elif kind == "optional":
                    leg, seq, idx, opt = args
                    want_row(case, leg, seq, idx)["optional"] = opt
                elif kind == "spawn":
                    leg, seq, idx, spawn = args
                    want_row(case, leg, seq, idx)["spawn"] = spawn
                elif kind == "tally":
                    key, value = args
                    case["tally"][key] = value
                elif kind == "same":
                    other = case_by_var.get(args)
                    if other is not None:
                        case["same_as"] = other["name"]
            continue
        raise SystemExit("%s: unrecognized statement: %r" % (name, st))
    return cases


def want_row(case, leg, seq, idx):
    for w, r in zip(case["want"], case["rows"]):
        if (r["leg"], r["seq"], r["idx"]) == (leg, seq, idx):
            return w
    raise SystemExit("%s: no row leg %d seq %d idx %d" % (case["name"], leg, seq, idx))


def normalize(body):
    return re.sub(r"\s+", " ", strip_comments(body)).strip()


def build(src):
    funcs = functions(strip_comments(src))
    missing = [f for f in MATCHER_FUNCTIONS if f not in funcs]
    if missing:
        raise SystemExit("the module's test table lost these functions: %s" % ", ".join(missing))
    doc = {
        "source": "the server module's plan-match test table (tools/test_forever_plan_match.cpp)",
        "matched_yd": 5,
        "near_yd": 15,
        "matcher_functions": MATCHER_FUNCTIONS,
        "function_sha256": {f: hashlib.sha256(normalize(funcs[f]).encode()).hexdigest() for f in MATCHER_FUNCTIONS},
        "cases": [],
    }
    for f in MATCHER_FUNCTIONS:
        doc["cases"].extend(parse_function(f, funcs[f]))
    for c in doc["cases"]:
        if not any(w["state"] is not None or w["spawn"] is not None or w["optional"] is not None for w in c["want"]) and not c["tally"] and "same_as" not in c:
            raise SystemExit("%s: no expectation came out of the table" % c["name"])
    return doc


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--cpp", required=True, help="the module's tools/test_forever_plan_match.cpp")
    ap.add_argument("--out", help="write the case file here")
    ap.add_argument("--check", help="fail when this case file is out of date")
    a = ap.parse_args()
    with open(a.cpp, encoding="utf-8") as fh:
        doc = build(fh.read())
    text = json.dumps(doc, indent=1) + "\n"
    if a.check:
        with open(a.check, encoding="utf-8") as fh:
            old = fh.read()
        if old != text:
            raise SystemExit("%s is out of date: the module's table changed; regenerate it" % a.check)
        print("%s: up to date (%d cases, %d functions)" % (a.check, len(doc["cases"]), len(doc["matcher_functions"])))
        return
    if not a.out:
        raise SystemExit("--out or --check is required")
    with open(a.out, "w", encoding="utf-8") as fh:
        fh.write(text)
    print("%s: %d cases, %d functions" % (a.out, len(doc["cases"]), len(doc["matcher_functions"])))


if __name__ == "__main__":
    main()
