// Package lexer identifies the roles of numbers in a release name. It uses
// the numeric network from the internal classifier, exported by training/export_scope.py.
package lexer

import (
	_ "embed"
	"encoding/binary"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

//go:embed roles.bin
var weights string

const width = 48

type vector [width]float32
type matrix [width]vector
type layerNorm struct{ Gain, Bias vector }
type network struct {
	Embedding [173]vector
	Layers    [6]struct {
		Norm   layerNorm
		Conv   [3]matrix
		Bias   vector
		Out    matrix
		Offset vector
	}
	Norm layerNorm
	Head [width][12]float32
	Bias [12]float32
}

var (
	model  network
	vocab  = map[string]int{}
	labels []string
	parts  = regexp.MustCompile(`\p{Nd}+|[第季集话話期全제화회기]|시즌|[\p{L}\p{Nl}\p{No}]+| +|(?s:.)`)
)

func init() {
	words, rest, _ := strings.Cut(weights, "\n")
	names, data, _ := strings.Cut(rest, "\n")
	for i, word := range strings.Fields(words) {
		vocab[word] = i
	}
	labels = strings.Fields(names)
	if len(vocab) != len(model.Embedding) || len(labels) != len(model.Bias) || len(data) != binary.Size(&model) {
		panic("invalid release lexer weights")
	}
	if err := binary.Read(strings.NewReader(data), binary.LittleEndian, &model); err != nil {
		panic(err)
	}
}

// Normalize keeps one rune per input rune. Numeric offsets refer to the
// normalized name so the grammar and the network use the same separators.
func Normalize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r > ' ' && r < 127:
			return r
		case strings.ContainsRune("–—−‐‑﹣－", r):
			return '-'
		case r == '×':
			return 'x'
		case r == '、':
			return ','
		case r >= '！' && r <= '～':
			return r - 0xfee0
		case unicode.IsSpace(r):
			return ' '
		case r > '9' && unicode.IsDigit(r):
			for _, rr := range unicode.Nd.R16 {
				if uint32(r) >= uint32(rr.Lo) && uint32(r) <= uint32(rr.Hi) {
					return '0' + (r-rune(rr.Lo))%10
				}
			}
			for _, rr := range unicode.Nd.R32 {
				if uint32(r) >= rr.Lo && uint32(r) <= rr.Hi {
					return '0' + (r-rune(rr.Lo))%10
				}
			}
		}
		return r
	}, s)
}

func digit(s string) int {
	if len(s) > 4 {
		return 7
	}
	n := 0
	for _, d := range s {
		n = n*10 + int(d-'0')
	}
	if n == 0 {
		return 10
	}
	if n >= 1900 && n <= 2099 {
		return 8
	}
	switch n {
	case 240, 360, 480, 576, 720, 1080, 1440, 2160, 4320:
		return 9
	}
	if s[0] == '0' {
		return 11
	}
	return len(s) + 2
}

func (l *layerNorm) apply(x, y *vector) {
	var mean, variance float32
	for _, v := range x {
		mean += v
	}
	mean /= width
	for _, v := range x {
		variance += (v - mean) * (v - mean)
	}
	scale := 1 / float32(math.Sqrt(float64(variance/width)+1e-5))
	for i, v := range x {
		y[i] = (v-mean)*scale*l.Gain[i] + l.Bias[i]
	}
}

func (m *matrix) add(x, y *vector) {
	for i, v := range x {
		row := &m[i]
		for j := range y {
			y[j] += v * row[j]
		}
	}
}

// Role reports the combined probability of a number being a season (or
// episode), including range endpoints. The separator decides list vs range.
type Role struct {
	Label                       string
	Confidence, Season, Episode float64
}

func Evidence(name string) map[int]Role {
	if utf8.RuneCountInString(name) > 512 {
		return nil
	}
	tokens := parts.FindAllStringIndex(name, -1)
	x := make([]vector, len(tokens))
	var numbers []int
	for i, span := range tokens {
		s := name[span[0]:span[1]]
		var id int
		switch {
		case s[0] >= '0' && s[0] <= '9':
			id = digit(s)
			numbers = append(numbers, i)
		case s[0] == ' ':
			id = 2
		default:
			id = vocab[strings.ToLower(norm.NFKC.String(s))]
			if id == 0 {
				id = 1
			}
		}
		x[i] = model.Embedding[id]
	}
	if len(numbers) == 0 {
		return nil
	}
	y := make([]vector, len(x))
	for k, d := range [...]int{1, 2, 4, 8, 2, 1} {
		l := &model.Layers[k]
		for i := range x {
			l.Norm.apply(&x[i], &y[i])
		}
		for i := range x {
			h := l.Bias
			for j := range l.Conv {
				if p := i + (j-1)*d; p >= 0 && p < len(y) {
					l.Conv[j].add(&y[p], &h)
				}
			}
			for j, v := range h {
				h[j] = .5 * v * (1 + float32(math.Tanh(.7978845608*float64(v+.044715*v*v*v))))
				x[i][j] += l.Offset[j]
			}
			l.Out.add(&h, &x[i])
		}
	}
	out := make(map[int]Role, len(numbers))
	for _, i := range numbers {
		model.Norm.apply(&x[i], &y[i])
		score := model.Bias
		for j, v := range y[i] {
			for k := range score {
				score[k] += v * model.Head[j][k]
			}
		}
		best := 0
		for j, v := range score {
			if v > score[best] {
				best = j
			}
		}
		var p [12]float64
		var sum float64
		for j, v := range score {
			p[j] = math.Exp(float64(v - score[best]))
			sum += p[j]
		}
		out[tokens[i][0]] = Role{labels[best], 1 / sum, (p[1] + p[3]) / sum, (p[2] + p[4]) / sum}
	}
	return out
}
