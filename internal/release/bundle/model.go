// Package bundle recognizes releases that need review even when the
// episode grammar cannot determine membership. It never provides numbers.
package bundle

import (
	_ "embed"
	"encoding/json"
	"math"
	"strings"
	"unicode"

	"github.com/noxaur/roarr/internal/release/lexer"
)

//go:embed weights.json
var data []byte

type scores [6]float64

var model struct {
	Classes [6]string
	Bias    scores
	Weights map[string]scores
	Minimum float64
}

var words = map[string]bool{}

func init() {
	if err := json.Unmarshal(data, &model); err != nil {
		panic(err)
	}
	if model.Classes != [6]string{"n", "p", "c", "u", "m", "x"} || model.Minimum <= 0 || model.Minimum > 1 {
		panic("invalid release bundle model")
	}
	for _, word := range strings.Fields(`s e x ep eps episode episodes temporada temporadas saison saisons season seasons staffel serie séries series seizoen stagione épisode capítulos episodios cap 第 季 期 全 话 話 集 시즌 сезон
    all full entire complete collection completebox complet completa completas completo integrale intégrale todos todas las as pack batch box set boxset omnibus trilogy duology quadrilogy tetralogy anthology saga double feature movies movie film films dvd bd tv remux bluray bdrip
    extra extras ova ovas oad oads oav oavs special specials bonus trailer missing minus only excluding except partial with without plus part parts disc disk volume vol chapter book of and to through al et y und a
    first second third fourth fifth sixth one two three four five six seven eight nine ten`) {
		words[word] = true
	}
}

// Features masks all title words and actual episode values before making
// structural n-grams. Training and production use this same tokenizer.
func Features(name string) []string {
	tokens := []string{"^"}
	add := func(tok string) {
		if tok != "?" || tokens[len(tokens)-1] != "?" {
			tokens = append(tokens, tok)
		}
	}
	s := strings.ToLower(lexer.Normalize(name))
	for len(s) > 0 {
		b := s[0]
		switch {
		case b >= '0' && b <= '9':
			j := 1
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			switch s[:j] {
			case "720", "1080", "2160", "480", "576", "264", "265":
				add("hd")
			default:
				if j == 4 && s[:j] >= "1900" && s[:j] <= "2099" {
					add("yr")
				} else {
					add("#")
				}
			}
			s = s[j:]
		case b >= 'a' && b <= 'z' || b >= 128:
			j := 0
			for pos, r := range s {
				if !unicode.IsLetter(r) || strings.ContainsRune("第季期全话話集", r) {
					if pos == 0 {
						j = len(string(r))
					}
					break
				}
				j = pos + len(string(r))
			}
			tok := s[:j]
			if words[tok] {
				add(tok)
			} else {
				add("?")
			}
			s = s[j:]
		default:
			switch b {
			case '(', '[':
				add("[")
			case ')', ']':
				add("]")
			case '-', '~':
				add("-")
			case '+', '&', ',', '/':
				add("+")
			}
			s = s[1:]
		}
	}
	add("$")
	result := make([]string, 0, 3*len(tokens))
	for j, t := range tokens {
		result = append(result, t)
		if j > 0 {
			result = append(result, tokens[j-1]+" "+t)
		}
		if j > 1 {
			result = append(result, tokens[j-2]+" "+tokens[j-1]+" "+t)
		}
	}
	return result
}

// Predict returns a review hint only above the development-set threshold.
func Predict(name string) string {
	v := model.Bias
	seen := make(map[string]bool)
	for _, f := range Features(name) {
		if w, ok := model.Weights[f]; ok && !seen[f] {
			seen[f] = true
			for j, x := range w {
				v[j] += x
			}
		}
	}
	best := 0
	for j, x := range v {
		if x > v[best] {
			best = j
		}
	}
	sum := 0.0
	for _, x := range v {
		sum += math.Exp(x - v[best])
	}
	if 1/sum < model.Minimum {
		return ""
	}
	return model.Classes[best]
}
func probability(bias float64, weights map[string]float64, features []string) float64 {
	seen := make(map[string]bool)
	for _, f := range features {
		if w, ok := weights[f]; ok && !seen[f] {
			bias += w
			seen[f] = true
		}
	}
	return 1 / (1 + math.Exp(-bias))
}
