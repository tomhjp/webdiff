package wkdiff

import (
	"slices"
	"strings"
	"unicode"
)

// This file is a small fuzzy matcher, as in fzf: each word of the query
// must be in the text with its letters in order, but not always side by
// side. A match gets more points when its letters are side by side and
// when they start a word, so that the best matches come first.

// fuzzyMatch is the result of a query on one text.
type fuzzyMatch struct {
	score int
	pos   []int // the matched runes of the text, in order
}

const (
	fuzzyChar        = 16 // each matched rune
	fuzzyConsecutive = 12 // a matched rune right after the last one
	fuzzyBoundary    = 10 // a matched rune at the start of a word
	fuzzyFirst       = 8  // the first rune of the text
	fuzzyGap         = 1  // each rune between two matched runes
)

// fuzzyTerms splits a query into its words.
func fuzzyTerms(query string) [][]rune {
	var out [][]rune
	for _, w := range strings.Fields(query) {
		out = append(out, []rune(w))
	}
	return out
}

// fuzzy matches the terms of a query on text. ok is false if a term is
// not in the text. A term with no upper case letter ignores case.
func fuzzy(terms [][]rune, text []rune) (m fuzzyMatch, ok bool) {
	var lower []rune
	for _, term := range terms {
		fold := !slices.ContainsFunc(term, unicode.IsUpper)
		hay := text
		if fold {
			if lower == nil {
				lower = make([]rune, len(text))
				for i, r := range text {
					lower[i] = unicode.ToLower(r)
				}
			}
			hay = lower
		}
		score, pos, found := fuzzyTerm(term, hay, text)
		if !found {
			return fuzzyMatch{}, false
		}
		m.score += score
		m.pos = append(m.pos, pos...)
	}
	slices.Sort(m.pos)
	m.pos = slices.Compact(m.pos)
	return m, true
}

// fuzzyTerm finds term in hay, as fzf v1 does: the first match from the
// left, then the shortest match that ends at its end. orig is the text
// with its case, for the word boundaries.
func fuzzyTerm(term, hay, orig []rune) (int, []int, bool) {
	if len(term) == 0 {
		return 0, nil, true
	}
	// The end of the first match from the left.
	ti, end := 0, -1
	for i, r := range hay {
		if r == term[ti] {
			ti++
			if ti == len(term) {
				end = i
				break
			}
		}
	}
	if end < 0 {
		return 0, nil, false
	}
	// From the end, go back to the latest start.
	pos := make([]int, len(term))
	ti = len(term) - 1
	for i := end; i >= 0; i-- {
		if hay[i] == term[ti] {
			pos[ti] = i
			if ti == 0 {
				break
			}
			ti--
		}
	}
	score := 0
	for k, i := range pos {
		score += fuzzyChar
		if fuzzyBoundaryAt(orig, i) {
			score += fuzzyBoundary
		}
		if i == 0 {
			score += fuzzyFirst
		}
		if k > 0 {
			if i == pos[k-1]+1 {
				score += fuzzyConsecutive
			} else {
				score -= fuzzyGap * (i - pos[k-1] - 1)
			}
		}
	}
	return score, pos, true
}

// fuzzyBoundaryAt reports whether the rune at i starts a word: the first
// rune, a rune after a separator, or an upper case rune after a lower
// case one.
func fuzzyBoundaryAt(s []rune, i int) bool {
	if i == 0 {
		return true
	}
	prev, r := s[i-1], s[i]
	switch {
	case strings.ContainsRune("/\\_-. :,;()[]{}\"'`<>=", prev):
		return !strings.ContainsRune("/\\_-. ", r)
	case unicode.IsLower(prev) && unicode.IsUpper(r):
		return true
	case !unicode.IsLetter(prev) && !unicode.IsDigit(prev) && (unicode.IsLetter(r) || unicode.IsDigit(r)):
		return true
	}
	return false
}

// fuzzyFilter returns the indexes of the texts that match query, the
// best first, and their matches. With an empty query, it returns all
// texts in their order.
func fuzzyFilter(query string, texts [][]rune) ([]int, []fuzzyMatch) {
	terms := fuzzyTerms(query)
	type hit struct {
		i int
		m fuzzyMatch
	}
	var hits []hit
	for i, t := range texts {
		if m, ok := fuzzy(terms, t); ok {
			hits = append(hits, hit{i, m})
		}
	}
	if len(terms) > 0 {
		slices.SortStableFunc(hits, func(a, b hit) int {
			if a.m.score != b.m.score {
				return b.m.score - a.m.score
			}
			return len(texts[a.i]) - len(texts[b.i])
		})
	}
	idx := make([]int, len(hits))
	ms := make([]fuzzyMatch, len(hits))
	for k, h := range hits {
		idx[k], ms[k] = h.i, h.m
	}
	return idx, ms
}
