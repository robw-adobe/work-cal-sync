package whenparse

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// tokenKind enumerates the lexical categories produced by tokenize.
// The set is intentionally narrow: each kind corresponds to a shape
// the higher-level handlers in this package care about.
type tokenKind int

const (
	tokWord        tokenKind = iota // bare alphabetic word
	tokNumber                       // integer literal
	tokDate                         // YYYY-MM-DD
	tokTime                         // HH:MM (also tolerates H:MM)
	tokDateTime                     // YYYY-MM-DD plus HH:MM(:SS) joined by `t` or a single space
	tokRFC3339                      // RFC3339 timestamp with mandatory seconds and timezone
	tokPunctuation                  // any single non-word character that survived normalization
)

// String renders a tokenKind for diagnostics. The names match the
// vocabulary used in the design document.
func (k tokenKind) String() string {
	switch k {
	case tokWord:
		return "word"
	case tokNumber:
		return "number"
	case tokDate:
		return "date"
	case tokTime:
		return "time"
	case tokDateTime:
		return "datetime"
	case tokRFC3339:
		return "rfc3339"
	case tokPunctuation:
		return "punctuation"
	}
	return "unknown"
}

// token is the unit produced by tokenize. value holds the literal
// substring from the already-normalized input, so callers do not have
// to re-trim or re-lowercase.
type token struct {
	kind  tokenKind
	value string
}

// thruRe rewrites only the bare word `thru`, leaving longer words
// such as `thrust` or `throughput` alone.
var thruRe = regexp.MustCompile(`\bthru\b`)

// normalize prepares input for tokenize: lower-case the phrase,
// expand two well-known synonyms (`thru` → `through`, `&` → `and`),
// then collapse any run of whitespace down to a single ASCII space.
// The result is idempotent — feeding it back into normalize produces
// the same string.
func normalize(s string) string {
	s = strings.ToLower(s)
	// Substitute synonyms before whitespace collapsing so the new
	// word boundaries created by the substitution are still picked
	// up by the final Fields/Join pass. `&` is expanded with
	// surrounding spaces so `monday&friday` becomes three tokens
	// rather than one fused word.
	s = strings.ReplaceAll(s, "&", " and ")
	s = thruRe.ReplaceAllString(s, "through")
	s = strings.Join(strings.Fields(s), " ")
	return s
}

// lexMatchers are the patterns tokenize tries at each scanner
// position. Order is significant: more specific compound shapes must
// be tried first so they are not stolen by a shorter pattern — a
// bare date would otherwise eat the date prefix of an RFC3339 stamp.
// Each pattern is anchored to the current position with `^`.
//
// normalize lower-cases the input, so the canonical RFC3339 `T` and
// `Z` appear here as `t` and `z`. The parsing layer is responsible
// for re-uppercasing before handing the literal to time.Parse.
var lexMatchers = []struct {
	re   *regexp.Regexp
	kind tokenKind
}{
	{regexp.MustCompile(`^\d{4}-\d{2}-\d{2}t\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:z|[+-]\d{2}:\d{2})`), tokRFC3339},
	{regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[t ]\d{1,2}:\d{2}(?::\d{2})?`), tokDateTime},
	{regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`), tokDate},
	{regexp.MustCompile(`^\d{1,2}:\d{2}`), tokTime},
	{regexp.MustCompile(`^\d+`), tokNumber},
	{regexp.MustCompile(`^[a-z]+`), tokWord},
}

// tokenize splits a phrase into a flat slice of tokens. Whitespace is
// treated as a token separator, except when it appears inside the
// recognised `YYYY-MM-DD HH:MM` datetime compound — that case is
// matched as a single token before the scanner ever sees the space
// as a delimiter.
//
// tokenize calls normalize first, so callers do not have to. Anything
// that none of the matchers accept is emitted as a single punctuation
// token rather than silently dropped, leaving the parsing layer free
// to decide what (if anything) to do with it.
func tokenize(s string) []token {
	s = normalize(s)
	var tokens []token
	i := 0
	for i < len(s) {
		if s[i] == ' ' {
			i++
			continue
		}
		matched := false
		for _, m := range lexMatchers {
			if loc := m.re.FindStringIndex(s[i:]); loc != nil {
				tokens = append(tokens, token{kind: m.kind, value: s[i : i+loc[1]]})
				i += loc[1]
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		// Single rune of punctuation; emit it and advance one rune.
		r, size := utf8.DecodeRuneInString(s[i:])
		tokens = append(tokens, token{kind: tokPunctuation, value: string(r)})
		i += size
	}
	return tokens
}
