package scoring

import (
	"regexp"
	"strings"
	"unicode"
)

type Scores struct {
	MER float64 `json:"mer"`
	WER float64 `json:"wer"`
	CER float64 `json:"cer"`
}

func Compute(reference, hypothesis string) Scores {
	refMixed := MixedTokens(reference)
	hypMixed := MixedTokens(hypothesis)
	refWords := WordTokens(reference)
	hypWords := WordTokens(hypothesis)
	refChars := HanChars(reference)
	hypChars := HanChars(hypothesis)
	return Scores{
		MER: rate(refMixed, hypMixed),
		WER: rate(refWords, hypWords),
		CER: rate(refChars, hypChars),
	}
}

func MixedTokens(s string) []string {
	s = normalize(s)
	var out []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			out = append(out, string(word))
			word = word[:0]
		}
	}
	for _, r := range s {
		if isHan(r) {
			flush()
			out = append(out, string(r))
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			word = append(word, r)
			continue
		}
		flush()
	}
	flush()
	return out
}

func WordTokens(s string) []string {
	s = normalize(s)
	var out []string
	for _, token := range strings.Fields(s) {
		if regexp.MustCompile(`[a-z0-9]+`).MatchString(token) {
			out = append(out, regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(token, ""))
		}
	}
	return compact(out)
}

func HanChars(s string) []string {
	var out []string
	for _, r := range s {
		if isHan(r) {
			out = append(out, string(r))
		}
	}
	return out
}

func normalize(s string) string {
	s = strings.ToLower(s)
	s = strings.Join(strings.Fields(s), " ")
	return s
}

func isHan(r rune) bool {
	return unicode.Is(unicode.Han, r)
}

func compact(tokens []string) []string {
	out := tokens[:0]
	for _, token := range tokens {
		if token != "" {
			out = append(out, token)
		}
	}
	return out
}

func rate(ref, hyp []string) float64 {
	if len(ref) == 0 {
		if len(hyp) == 0 {
			return 0
		}
		return 1
	}
	return float64(levenshtein(ref, hyp)) / float64(len(ref))
}

func levenshtein(a, b []string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			cur[j] = min3(cur[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func min3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}
