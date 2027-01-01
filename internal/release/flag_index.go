package release

import (
	"regexp/syntax"
	"unicode/utf8"
)

// Keep the low five bits of each byte to fold ASCII case into an 8 KiB
// table. A collision only adds a candidate. The regexp decides the match.
var flagPrefixes [32][32]uint64
var alwaysCheckFlags uint64

func init() {
	if len(flagRules) > 64 {
		panic("too many flag rules")
	}
	for n, rule := range flagRules {
		re, err := syntax.Parse(rule.re.String(), syntax.Perl)
		if err != nil {
			panic(err)
		}
		prog, err := syntax.Compile(re.Simplify())
		if err != nil {
			panic(err)
		}
		bit := uint64(1) << n
		// Follow every path to its first two bytes. Ignoring assertions
		// such as word boundaries can only add candidates.
		var visit func(uint32, int)
		seen := map[[2]int]bool{}
		visit = func(pc uint32, first int) {
			key := [2]int{int(pc), first}
			if seen[key] {
				return
			}
			seen[key] = true
			inst := &prog.Inst[pc]
			switch inst.Op {
			case syntax.InstAlt, syntax.InstAltMatch:
				visit(inst.Arg, first)
				visit(inst.Out, first)
			case syntax.InstCapture, syntax.InstEmptyWidth, syntax.InstNop:
				visit(inst.Out, first)
			case syntax.InstRune, syntax.InstRune1:
				for b := 0; b < utf8.RuneSelf; b++ {
					if !inst.MatchRune(rune(b)) {
						continue
					}
					if first < 0 {
						visit(inst.Out, b&31)
					} else {
						flagPrefixes[first][b&31] |= bit
					}
				}
			default:
				// A short match or a wildcard needs the full check.
				alwaysCheckFlags |= bit
			}
		}
		visit(uint32(prog.Start), -1)
	}
}

func flagCandidates(s string) uint64 {
	mask := alwaysCheckFlags
	for j := 0; j < len(s); j++ {
		if s[j] >= utf8.RuneSelf {
			// Unicode case folding can match an ASCII tag such as SAMPLE.
			return ^uint64(0)
		}
		if j > 0 {
			mask |= flagPrefixes[s[j-1]&31][s[j]&31]
		}
	}
	return mask
}
