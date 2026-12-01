// Package search is the q parameter of the lists: words separated by spaces,
// each of which must be found, as a part and ignoring case, in the text a
// row shows. The hub and the in-memory server both match with it, on the rows
// a list has already read, before it is sorted and paged, so that the two
// give the same answer.
//
// Case is ignored by Unicode's simple case folding (the folding of
// strings.EqualFold): "Ä" finds "ä", "Σ" finds "ς", the Kelvin sign finds
// "k". Foldings that change the length of a text, such as "ß" and "ss", are
// not made.
package search

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Query is a parsed q: its words, folded. The zero Query matches every row.
type Query struct {
	words []string
}

// Parse splits q into words at white space and folds them. A nil or blank q
// gives a Query that matches everything.
func Parse(q *string) Query {
	if q == nil {
		return Query{}
	}
	return Query{words: strings.Fields(Fold(*q))}
}

// Empty reports whether the query matches everything.
func (q Query) Empty() bool { return len(q.words) == 0 }

// Match reports whether every word of the query is found in one of texts.
// A word must be found inside one text: it never spans two.
func (q Query) Match(texts ...string) bool {
	if len(q.words) == 0 {
		return true
	}
	// The texts are folded once and joined by a line break, which no word
	// holds (Fields splits at it), so a word cannot match across two texts.
	var b strings.Builder
	for i, t := range texts {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(Fold(t))
	}
	all := b.String()
	for _, w := range q.words {
		if !strings.Contains(all, w) {
			return false
		}
	}
	return true
}

// Fold maps every rune of s to one member of its simple case-folding orbit:
// two texts that strings.EqualFold calls equal fold to the same string.
func Fold(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(s)
	}
	return strings.Map(foldRune, s)
}

// foldRune is the smallest rune of r's orbit, lower-cased when that is an
// ASCII letter, so that the ASCII path of Fold and this one agree (the orbit
// of "k" holds "K", "k" and the Kelvin sign).
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < least {
			least = f
		}
	}
	if least < utf8.RuneSelf {
		return unicode.ToLower(least)
	}
	return least
}
