package httpapi

import (
	"bytes"
	"encoding/json"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	notUTF8Detail   = "the request body is not UTF-8 text: a file in another encoding must be saved as UTF-8 first"
	surrogateDetail = "the request body has a \\u escape that is half of a character: no text can hold it"
	tailDetail      = "the request body has something after its JSON value: a request carries one value"
)

// lossyBody says why a body would not reach the handler as it was sent, or
// is empty. Go's JSON decoder puts U+FFFD in the place of a byte that is not
// UTF-8 and of half a surrogate pair, and the validator reads the first
// value of a body and leaves the rest: the hub would store another text than
// the caller's, or less of it, and answer that all is well. A body that is
// no JSON in another way is left to the validator, which says where. What is
// said here never repeats the body: it may hold a secret.
func lossyBody(b []byte) string {
	switch {
	case !utf8.Valid(b):
		return notUTF8Detail
	case halfCharacter(b):
		return surrogateDetail
	case !json.Valid(b):
		var first json.RawMessage
		if json.NewDecoder(bytes.NewReader(b)).Decode(&first) == nil {
			return tailDetail
		}
	}
	return ""
}

// halfCharacter reports whether a \u escape of b is a surrogate without its
// other half.
func halfCharacter(b []byte) bool {
	escaped := func(i int) rune {
		if i+6 > len(b) || b[i] != '\\' || b[i+1] != 'u' {
			return -1
		}
		r, err := strconv.ParseUint(string(b[i+2:i+6]), 16, 16)
		if err != nil {
			return -1
		}
		return rune(r)
	}
	for i := bytes.IndexByte(b, '\\'); i >= 0 && i < len(b); i++ {
		if b[i] != '\\' {
			continue
		}
		if r := escaped(i); utf16.IsSurrogate(r) {
			if utf16.DecodeRune(r, escaped(i+6)) == utf8.RuneError {
				return true
			}
			i += 6
		}
		i++ // what follows the backslash is part of the escape
	}
	return false
}
