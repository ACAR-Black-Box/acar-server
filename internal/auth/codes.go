package auth

import (
	"crypto/rand"
	"strings"
	"unicode"
)

// codeAlphabet has no characters that are easily mistaken for one another
// when read from a log and typed: no 0/O, no 1/I/L, and no U (as in Crockford's base32).
const codeAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"

// randomCode returns groups of 4 random characters from codeAlphabet,
// separated by dashes: 3 groups carry about 59 bits, 4 groups about 78.
func randomCode(groups int) string {
	var b strings.Builder
	for i := range groups * 4 {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(codeAlphabet[randomIndex(len(codeAlphabet))])
	}
	return b.String()
}

// randomIndex returns a uniformly random number in [0, n), for n <= 256.
func randomIndex(n int) int {
	limit := 256 - 256%n // reject the bytes that would make low values likelier
	var b [1]byte
	for {
		rand.Read(b[:])
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}

// normalizeCode turns a code as typed into its canonical form: upper case,
// without dashes or spaces.
func normalizeCode(typed string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToUpper(r)
	}, typed)
}
