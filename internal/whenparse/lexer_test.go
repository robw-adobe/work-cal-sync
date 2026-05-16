package whenparse

import (
	"reflect"
	"testing"
)

// TestNormalize covers the four jobs normalize is responsible for:
// case folding, whitespace collapsing, the `&` → ` and ` substitution,
// and the bare-word `thru` → `through` substitution. Each row is a
// small, focused example so a single failing assertion points at one
// behaviour.
func TestNormalize(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// Case folding.
		{"uppercase folds to lowercase", "TODAY", "today"},
		{"mixed case folds to lowercase", "Monday Through Friday", "monday through friday"},

		// Whitespace collapsing.
		{"collapses multiple spaces", "next   3   days", "next 3 days"},
		{"collapses tabs to single space", "monday\tthrough\tfriday", "monday through friday"},
		{"collapses newlines and mixed whitespace", "rest \n\t of  the\nweek", "rest of the week"},
		{"trims leading and trailing whitespace", "   today   ", "today"},
		{"empty input stays empty", "", ""},
		{"whitespace-only input becomes empty", "   \t\n  ", ""},

		// Synonym substitution.
		{"thru as bare word becomes through", "monday thru friday", "monday through friday"},
		{"thru with mixed case becomes through", "Monday THRU Friday", "monday through friday"},
		{"thrust does not get rewritten", "thrust", "thrust"},
		{"throughput does not get rewritten", "throughput", "throughput"},
		{"ampersand becomes and with surrounding spaces", "saturday & sunday", "saturday and sunday"},
		{"ampersand without surrounding spaces splits the word", "monday&friday", "monday and friday"},
		{"multiple ampersands all expand", "a&b&c", "a and b and c"},

		// Combined transforms.
		{"folds case, expands thru, collapses whitespace at once",
			"  MONDAY  thru   FRIDAY  ", "monday through friday"},
		{"folds case, expands &, collapses whitespace at once",
			"  Saturday  &   SUNDAY  ", "saturday and sunday"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalize(tt.in); got != tt.want {
				t.Errorf("normalize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestNormalizeIdempotent asserts that running normalize twice yields
// the same string as running it once. The downstream tokenize relies
// on the output being already-normalized, so accidental non-idempotence
// would silently break tokenization.
func TestNormalizeIdempotent(t *testing.T) {
	inputs := []string{
		"  MONDAY  thru   FRIDAY  ",
		"saturday & sunday",
		"next 3 days",
		"2026-05-25T14:00:00Z",
		"rest of the week",
		"thrust through the door",
		"a&b&c",
		"",
		"   ",
	}
	for _, in := range inputs {
		t.Run(in, func(t *testing.T) {
			once := normalize(in)
			twice := normalize(once)
			if once != twice {
				t.Errorf("normalize not idempotent for %q: once=%q twice=%q", in, once, twice)
			}
		})
	}
}

// TestTokenize covers each tokenKind plus the multi-token phrases
// that appear in the design's grammar reference. Tokenize calls
// normalize first, so inputs here can be raw user phrases (mixed case,
// extra whitespace) without any pre-processing.
func TestTokenize(t *testing.T) {
	// Small constructors keep each row readable. Token values come
	// from the already-normalized input, so they are lower-case.
	w := func(v string) token { return token{kind: tokWord, value: v} }
	n := func(v string) token { return token{kind: tokNumber, value: v} }
	d := func(v string) token { return token{kind: tokDate, value: v} }
	tm := func(v string) token { return token{kind: tokTime, value: v} }
	dt := func(v string) token { return token{kind: tokDateTime, value: v} }
	rfc := func(v string) token { return token{kind: tokRFC3339, value: v} }
	p := func(v string) token { return token{kind: tokPunctuation, value: v} }

	tests := []struct {
		name string
		in   string
		want []token
	}{
		// Single-token shapes.
		{"empty input yields no tokens", "", nil},
		{"whitespace-only input yields no tokens", "   \t  ", nil},
		{"single bare word", "today", []token{w("today")}},
		{"single integer", "3", []token{n("3")}},
		{"bare date", "2026-05-25", []token{d("2026-05-25")}},
		{"bare time HH:MM", "13:00", []token{tm("13:00")}},
		{"bare time with single-digit hour", "9:30", []token{tm("9:30")}},
		{"datetime with T separator", "2026-05-25T14:00", []token{dt("2026-05-25t14:00")}},
		{"datetime with space separator", "2026-05-25 14:00", []token{dt("2026-05-25 14:00")}},
		{"datetime with seconds and T", "2026-05-25T14:00:00", []token{dt("2026-05-25t14:00:00")}},
		{"rfc3339 with Z", "2026-05-25T14:00:00Z", []token{rfc("2026-05-25t14:00:00z")}},
		{"rfc3339 with positive offset", "2026-05-25T14:00:00+02:00", []token{rfc("2026-05-25t14:00:00+02:00")}},
		{"rfc3339 with negative offset", "2026-05-25T14:00:00-07:00", []token{rfc("2026-05-25t14:00:00-07:00")}},
		{"rfc3339 with fractional seconds and Z", "2026-05-25T14:00:00.123Z", []token{rfc("2026-05-25t14:00:00.123z")}},

		// Mixed punctuation surfaces as punctuation tokens.
		{"comma between words", "today, friday",
			[]token{w("today"), p(","), w("friday")}},
		{"semicolon between words", "today; friday",
			[]token{w("today"), p(";"), w("friday")}},
		{"stray colon does not get absorbed by time matcher",
			"foo: bar", []token{w("foo"), p(":"), w("bar")}},
		{"slash between dates",
			"2026-05-25/2026-05-26",
			[]token{d("2026-05-25"), p("/"), d("2026-05-26")}},

		// Multi-token phrases from the grammar reference.
		{"monday through friday", "monday through friday",
			[]token{w("monday"), w("through"), w("friday")}},
		{"monday thru friday is normalized to through",
			"monday thru friday",
			[]token{w("monday"), w("through"), w("friday")}},
		{"next 3 days", "next 3 days",
			[]token{w("next"), n("3"), w("days")}},
		{"in 3 days", "in 3 days",
			[]token{w("in"), n("3"), w("days")}},
		{"3 days from now", "3 days from now",
			[]token{n("3"), w("days"), w("from"), w("now")}},
		{"tomorrow at HH:MM", "tomorrow at 14:00",
			[]token{w("tomorrow"), w("at"), tm("14:00")}},
		{"weekday at HH:MM", "monday at 9:30",
			[]token{w("monday"), w("at"), tm("9:30")}},
		{"rest of the week", "rest of the week",
			[]token{w("rest"), w("of"), w("the"), w("week")}},
		{"until weekday", "until friday",
			[]token{w("until"), w("friday")}},
		{"until date", "until 2026-05-25",
			[]token{w("until"), d("2026-05-25")}},
		{"composite through with two dates",
			"2026-05-25 through 2026-05-30",
			[]token{d("2026-05-25"), w("through"), d("2026-05-30")}},

		// Whitespace and case tolerance flows through tokenize.
		{"extra whitespace is collapsed before tokenizing",
			"  MONDAY   through   FRIDAY  ",
			[]token{w("monday"), w("through"), w("friday")}},
		{"ampersand expands into a separate word",
			"saturday & sunday",
			[]token{w("saturday"), w("and"), w("sunday")}},

		// Mixed shapes in one phrase.
		{"date plus time treated as two tokens when not joined by T or single space",
			"2026-05-25, 14:00",
			[]token{d("2026-05-25"), p(","), tm("14:00")}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tokenize(tt.in)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("tokenize(%q)\n got = %+v\nwant = %+v", tt.in, got, tt.want)
			}
		})
	}
}
