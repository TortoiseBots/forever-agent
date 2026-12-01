package tbmproto

import (
	"strconv"
	"strings"
)

// Expectations lists, in a fixed order, the case-file `expect` lines this
// result implies. The paths are the ones the Forever add-on contract driver
// (tools/tbmcontract/forever/contract.lua) compares: the reader's counts, its
// problem codes, and the hello fields of a hello that was read. A path the
// reader cannot derive is left out, never guessed.
func Expectations(r Result) []string {
	var out []string
	h := r.Hello
	if helloRead(h) {
		out = append(out, expectLine("hello.complete", boolString(h.Complete)))
		if h.Complete {
			out = append(out, expectLine("hello.transport", h.Transport))
		}
		if h.HasProto {
			out = append(out,
				expectLine("hello.proto", strconv.Itoa(h.Proto)),
				expectLine("hello.min_addon", strconv.Itoa(h.MinAddon)))
		}
		if h.HasVersion {
			out = append(out, expectLine("hello.version", h.Version))
		}
		if h.HasCaps {
			out = append(out, expectLine("hello.caps", strings.Join(h.Caps, ",")))
		}
		out = append(out,
			expectLine("hello.check", helloCheck(h)),
			expectLine("hello.has_verbs", boolString(h.HasVerbs)))
		if h.HasVerbs {
			out = append(out, expectLine("hello.verbs", strings.Join(h.Verbs, ",")))
		}
		out = append(out,
			expectLine("hello.latest_module", dashNone(h.LatestModule)),
			expectLine("hello.latest_addon", dashNone(h.LatestAddon)))
	}
	out = append(out,
		expectLine("roster.count", strconv.Itoa(len(r.Roster))),
		expectLine("ack.count", strconv.Itoa(len(r.Acks))),
		expectLine("err.count", strconv.Itoa(len(r.Errs))),
		expectLine("problems.count", strconv.Itoa(len(r.Problems))))
	for i, p := range r.Problems {
		out = append(out, expectLine("problem."+strconv.Itoa(i), p.Code))
	}
	return out
}

// helloRead reports whether any hello record reached the reader.
func helloRead(h Hello) bool {
	return h.Complete || h.HasProto || h.HasVersion || h.HasCaps || h.HasVerbs ||
		h.LatestModule != "" || h.LatestAddon != ""
}

// helloCheck names the hello.Check verdict in the contract's words.
func helloCheck(h Hello) string {
	switch err := h.Check(); err {
	case nil:
		return "ok"
	case ErrProtoIncompatible:
		return "proto-incompatible"
	default:
		return "hello-incomplete"
	}
}

func expectLine(path, value string) string { return "expect " + path + " " + value }

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// dashNone renders an absent field the way the add-on does.
func dashNone(s string) string {
	if s == "" || s == "-" {
		return "-"
	}
	return s
}
