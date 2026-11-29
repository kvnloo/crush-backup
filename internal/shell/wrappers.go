package shell

import (
	"slices"
	"strings"
)

// commandWrapper describes a command whose job is to run another command.
//
// Deciding anything about `nice curl` by looking at `nice` answers the wrong
// question: the command that runs is `curl`. Both the list of commands that
// may skip a prompt and the list of commands that must be refused need the
// same answer, so the peeling lives here, beside the matching, rather than
// in either list.
type commandWrapper struct {
	// name is the wrapper's command name.
	name string
	// boolFlags and valueFlags are every flag the wrapper may be given; a
	// value flag also consumes the next token (`nice -n 10 ls`). Any other
	// flag, or an abbreviated long one, makes the wrapper opaque.
	boolFlags, valueFlags []string
	// skipOperands is how many non-flag operands belong to the wrapper
	// itself before the inner command begins (`timeout 5 ls` → 1).
	skipOperands int
	// assigns marks env: a lone - means -i, and NAME=VALUE operands come
	// before the command.
	assigns bool
}

// commandWrappers lists only flags that leave the command, its PATH lookup
// and its directory alone, so env -S, -P, -C and -a are opaque.
var commandWrappers = []commandWrapper{
	{
		name:       "env",
		boolFlags:  []string{"-i", "--ignore-environment", "-0", "--null", "-v", "--debug"},
		valueFlags: []string{"-u", "--unset"},
		assigns:    true,
	},
	{name: "nohup"},
	{name: "nice", valueFlags: []string{"-n", "--adjustment"}},
	{
		name:         "timeout",
		boolFlags:    []string{"-p", "--preserve-status", "-f", "--foreground", "-v", "--verbose"},
		valueFlags:   []string{"-s", "--signal", "-k", "--kill-after"},
		skipOperands: 1,
	},
}

// maxWrapperDepth bounds how many nested wrappers are unwrapped, so a
// pathological `nohup nohup nohup …` cannot spin.
const maxWrapperDepth = 4

// ResolveArgv reduces an argv to the command it would actually run, peeling
// off any command wrappers in front of it. `nice -n 10 timeout 5 curl x`
// resolves to `curl x`.
//
// An argv that is not wrapped, or a wrapper with nothing after it, resolves
// to itself. Peeling stops at [maxWrapperDepth].
func ResolveArgv(argv []string) []string {
	for depth := 0; depth < maxWrapperDepth; depth++ {
		inner, ok := peelWrapper(argv)
		if !ok {
			return argv
		}
		argv = inner
	}
	return argv
}

// commandLayers returns argv and every command it wraps, outermost first:
// `env X=1 nice curl` yields `env X=1 nice curl`, `nice curl` and `curl`.
// Unlike [ResolveArgv] it skips env's NAME=VALUE operands, which would
// otherwise hide the command behind them. opaque reports a wrapper whose
// inner command can't be read from argv, such as `env -S 'curl x'`.
// Every peel shortens argv, so the walk ends without a depth limit, and
// every layer is non-empty.
func commandLayers(argv []string) (layers [][]string, opaque bool) {
	for len(argv) > 0 {
		layers = append(layers, argv)
		inner, ok, hidden := peel(argv)
		if hidden {
			return layers, true
		}
		if !ok {
			break
		}
		if wrapperFor(argv[0]).assigns {
			// GNU env treats any operand holding = as an assignment.
			for len(inner) > 0 && strings.Contains(inner[0], "=") {
				inner = inner[1:]
			}
		}
		argv = inner
	}
	return layers, false
}

// blockedName names the command a block refused, innermost match first, so
// `env X=1 curl` reports curl and `env X=1 ls` with env banned reports env.
func blockedName(args []string, blockFunc BlockFunc) string {
	layers, _ := commandLayers(args)
	for i := len(layers) - 1; i >= 0; i-- {
		if blockFunc(layers[i]) {
			return normalizeCommand(layers[i][0])
		}
	}
	if len(args) == 0 {
		return ""
	}
	return normalizeCommand(args[0])
}

// peelWrapper strips a leading command wrapper and returns the command it
// would run. The second result is false when argv is not a wrapper, is a
// wrapper with no inner command (`env` alone prints the environment), or
// hides its inner command behind an opaque flag.
func peelWrapper(argv []string) ([]string, bool) {
	inner, ok, _ := peel(argv)
	return inner, ok
}

// wrapperFor returns the wrapper named by cmd, or the zero wrapper.
func wrapperFor(cmd string) commandWrapper {
	name := normalizeCommand(cmd)
	idx := slices.IndexFunc(commandWrappers, func(w commandWrapper) bool { return w.name == name })
	if idx < 0 {
		return commandWrapper{}
	}
	return commandWrappers[idx]
}

// peel is [peelWrapper] that also reports whether a flag hid the inner
// command.
func peel(argv []string) (inner []string, ok, opaque bool) {
	if len(argv) == 0 {
		return nil, false, false
	}
	w := wrapperFor(argv[0])
	if w.name == "" {
		return nil, false, false
	}

	rest := argv[1:]
	operandsSkipped := 0
	for len(rest) > 0 {
		tok := rest[0]
		switch {
		case tok == "--":
			// Everything after -- is the inner command.
			rest = rest[1:]
			return rest, len(rest) > 0, false
		case tok == "-" && w.assigns:
			rest = rest[1:]
		case isFlag(tok) && operandsSkipped == 0:
			// getopt stops at the first operand, so `timeout 5 -s` runs -s.
			takesNext, known := w.scanFlag(tok)
			if !known {
				return nil, false, true
			}
			rest = rest[1:]
			if takesNext {
				if len(rest) == 0 {
					return nil, false, false
				}
				rest = rest[1:]
			}
		case operandsSkipped < w.skipOperands:
			operandsSkipped++
			rest = rest[1:]
		default:
			// First token that is not part of the wrapper's own
			// arguments: this is the command being wrapped.
			return rest, true, false
		}
	}
	// Wrapper with no inner command.
	return nil, false, false
}

// scanFlag reads flag tok the way getopt does. known is false for a flag
// outside the wrapper's spec; takesNext reports that the next token is the
// flag's value, as in `-iu FOO` but not `-uFOO` or `--unset=FOO`.
func (w commandWrapper) scanFlag(tok string) (takesNext, known bool) {
	if strings.HasPrefix(tok, "--") {
		name, _, inline := strings.Cut(tok, "=")
		switch {
		case slices.Contains(w.valueFlags, name):
			return !inline, true
		case slices.Contains(w.boolFlags, name) && !inline:
			return false, true
		}
		return false, false
	}
	for i := 1; i < len(tok); i++ {
		flag := "-" + tok[i:i+1]
		switch {
		case slices.Contains(w.valueFlags, flag):
			return i == len(tok)-1, true
		case !slices.Contains(w.boolFlags, flag):
			return false, false
		}
	}
	return false, true
}

// isFlag reports whether tok is a command-line flag rather than an operand.
func isFlag(tok string) bool {
	return len(tok) > 1 && strings.HasPrefix(tok, "-") && tok != "--"
}

// flagName strips any =value suffix from a flag token.
func flagName(tok string) string {
	name, _, _ := strings.Cut(tok, "=")
	return name
}
