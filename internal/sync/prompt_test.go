//go:build darwin

package sync

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func newTestPrompter(input string) (*Prompter, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return NewPrompter(strings.NewReader(input), out), out
}

func TestPrompter_Line_ReadsSingleLine(t *testing.T) {
	p, out := newTestPrompter("hello world\nignored\n")

	got, err := p.Line("name: ")
	if err != nil {
		t.Fatalf("Line() error: %v", err)
	}
	if got != "hello world" {
		t.Errorf("Line() = %q, want %q", got, "hello world")
	}
	if !strings.Contains(out.String(), "name: ") {
		t.Errorf("expected prompt written to out, got %q", out.String())
	}
}

func TestPrompter_Line_TrimsSurroundingWhitespace(t *testing.T) {
	p, _ := newTestPrompter("  spaced  \n")

	got, err := p.Line("> ")
	if err != nil {
		t.Fatalf("Line() error: %v", err)
	}
	if got != "spaced" {
		t.Errorf("Line() = %q, want %q", got, "spaced")
	}
}

func TestPrompter_Line_EOFReturnsErr(t *testing.T) {
	p, _ := newTestPrompter("")

	if _, err := p.Line("> "); !errors.Is(err, io.EOF) {
		t.Errorf("Line() err = %v, want io.EOF", err)
	}
}

func TestPrompter_LineDefault_EmptyReturnsDefault(t *testing.T) {
	p, out := newTestPrompter("\n")

	got, err := p.LineDefault("server", "https://example.com")
	if err != nil {
		t.Fatalf("LineDefault() error: %v", err)
	}
	if got != "https://example.com" {
		t.Errorf("LineDefault() = %q, want default", got)
	}
	if !strings.Contains(out.String(), "[default https://example.com]") {
		t.Errorf("expected default in prompt, got %q", out.String())
	}
}

func TestPrompter_LineDefault_NonEmptyReturnsInput(t *testing.T) {
	p, _ := newTestPrompter("https://other.example.com\n")

	got, err := p.LineDefault("server", "https://example.com")
	if err != nil {
		t.Fatalf("LineDefault() error: %v", err)
	}
	if got != "https://other.example.com" {
		t.Errorf("LineDefault() = %q, want user input", got)
	}
}

func TestPrompter_Int_EmptyReturnsDefault(t *testing.T) {
	p, _ := newTestPrompter("\n")

	got, err := p.Int("days back", 7)
	if err != nil {
		t.Fatalf("Int() error: %v", err)
	}
	if got != 7 {
		t.Errorf("Int() = %d, want 7 (default)", got)
	}
}

func TestPrompter_Int_ParsesValidNumber(t *testing.T) {
	p, _ := newTestPrompter("42\n")

	got, err := p.Int("days back", 7)
	if err != nil {
		t.Fatalf("Int() error: %v", err)
	}
	if got != 42 {
		t.Errorf("Int() = %d, want 42", got)
	}
}

func TestPrompter_Int_RetriesOnBadInput(t *testing.T) {
	// Two invalid attempts followed by a valid one.
	p, out := newTestPrompter("nope\nstill bad\n12\n")

	got, err := p.Int("days back", 7)
	if err != nil {
		t.Fatalf("Int() error: %v", err)
	}
	if got != 12 {
		t.Errorf("Int() = %d, want 12", got)
	}
	if !strings.Contains(out.String(), "Not a number") {
		t.Errorf("expected retry message in out, got %q", out.String())
	}
}

func TestPrompter_Int_ReturnsErrorAfterThreeBadAttempts(t *testing.T) {
	p, _ := newTestPrompter("a\nb\nc\n")

	_, err := p.Int("days back", 7)
	if err == nil {
		t.Fatal("Int() expected error after 3 bad attempts, got nil")
	}
}

func TestPrompter_Confirm_AcceptsYesVariants(t *testing.T) {
	cases := []string{"y", "Y", "yes", "YES", "Yes"}
	for _, c := range cases {
		p, _ := newTestPrompter(c + "\n")
		got, err := p.Confirm("ok?", false)
		if err != nil {
			t.Fatalf("Confirm(%q) error: %v", c, err)
		}
		if !got {
			t.Errorf("Confirm(%q) = false, want true", c)
		}
	}
}

func TestPrompter_Confirm_AcceptsNoVariants(t *testing.T) {
	cases := []string{"n", "N", "no", "NO", "No"}
	for _, c := range cases {
		p, _ := newTestPrompter(c + "\n")
		got, err := p.Confirm("ok?", true)
		if err != nil {
			t.Fatalf("Confirm(%q) error: %v", c, err)
		}
		if got {
			t.Errorf("Confirm(%q) = true, want false", c)
		}
	}
}

func TestPrompter_Confirm_EmptyUsesDefault(t *testing.T) {
	t.Run("default true", func(t *testing.T) {
		p, _ := newTestPrompter("\n")
		got, err := p.Confirm("ok?", true)
		if err != nil {
			t.Fatalf("Confirm() error: %v", err)
		}
		if !got {
			t.Errorf("Confirm() = false, want true (default)")
		}
	})
	t.Run("default false", func(t *testing.T) {
		p, _ := newTestPrompter("\n")
		got, err := p.Confirm("ok?", false)
		if err != nil {
			t.Fatalf("Confirm() error: %v", err)
		}
		if got {
			t.Errorf("Confirm() = true, want false (default)")
		}
	})
}

func TestPrompter_Confirm_RetriesOnInvalid(t *testing.T) {
	p, out := newTestPrompter("maybe\nyes\n")

	got, err := p.Confirm("ok?", false)
	if err != nil {
		t.Fatalf("Confirm() error: %v", err)
	}
	if !got {
		t.Errorf("Confirm() = false, want true")
	}
	if !strings.Contains(out.String(), "yes or no") {
		t.Errorf("expected reprompt message, got %q", out.String())
	}
}

func TestPrompter_Password_UsesInjectedReader(t *testing.T) {
	p, _ := newTestPrompter("")
	p.WithPasswordReader(func(prompt string) (string, error) {
		if prompt != "password: " {
			t.Errorf("password reader got prompt %q, want %q", prompt, "password: ")
		}
		return "s3cret", nil
	})

	got, err := p.Password("password: ")
	if err != nil {
		t.Fatalf("Password() error: %v", err)
	}
	if got != "s3cret" {
		t.Errorf("Password() = %q, want %q", got, "s3cret")
	}
}

func TestPrompter_Line_AcceptsLongPastedInput(t *testing.T) {
	// Simulate a pasted URL longer than the default scanner buffer (64 KiB)
	// to ensure the buffer-size override actually applies.
	long := strings.Repeat("a", 200*1024)
	p, _ := newTestPrompter(long + "\n")

	got, err := p.Line("> ")
	if err != nil {
		t.Fatalf("Line() error: %v", err)
	}
	if got != long {
		t.Errorf("Line() truncated long input: got %d bytes, want %d", len(got), len(long))
	}
}

func TestPick_ReturnsSelectedOption(t *testing.T) {
	p, out := newTestPrompter("2\n")

	options := []string{"alpha", "beta", "gamma"}
	got, err := Pick(p, "Choose one:", options, func(s string) string { return s })
	if err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	if got != "beta" {
		t.Errorf("Pick() = %q, want %q", got, "beta")
	}

	// Verify the prompt and numbered list were written.
	written := out.String()
	for _, want := range []string{"Choose one:", "1) alpha", "2) beta", "3) gamma", "Enter number: "} {
		if !strings.Contains(written, want) {
			t.Errorf("expected output to contain %q, got %q", want, written)
		}
	}
}

func TestPick_RetriesOnOutOfRangeInput(t *testing.T) {
	p, out := newTestPrompter("0\n2\n")

	options := []string{"alpha", "beta", "gamma"}
	got, err := Pick(p, "Choose one:", options, func(s string) string { return s })
	if err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	if got != "beta" {
		t.Errorf("Pick() = %q, want %q", got, "beta")
	}
	if !strings.Contains(out.String(), "Please enter a number between 1 and 3") {
		t.Errorf("expected reprompt message, got %q", out.String())
	}
}

func TestPick_RetriesOnTooLargeInput(t *testing.T) {
	p, _ := newTestPrompter("5\n1\n")

	options := []string{"alpha", "beta", "gamma"}
	got, err := Pick(p, "Choose one:", options, func(s string) string { return s })
	if err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	if got != "alpha" {
		t.Errorf("Pick() = %q, want %q", got, "alpha")
	}
}

func TestPick_RetriesOnNonNumericInput(t *testing.T) {
	p, out := newTestPrompter("abc\n2\n")

	options := []string{"alpha", "beta", "gamma"}
	got, err := Pick(p, "Choose one:", options, func(s string) string { return s })
	if err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	if got != "beta" {
		t.Errorf("Pick() = %q, want %q (second valid input should win)", got, "beta")
	}
	if !strings.Contains(out.String(), "Please enter a number between 1 and 3") {
		t.Errorf("expected reprompt message, got %q", out.String())
	}
}

func TestPick_EmptyOptionsReturnsError(t *testing.T) {
	p, _ := newTestPrompter("")

	_, err := Pick(p, "Choose:", []string{}, func(s string) string { return s })
	if err == nil {
		t.Fatal("Pick() with empty options expected error, got nil")
	}
}

func TestPick_ReturnsErrorAfterThreeBadAttempts(t *testing.T) {
	p, _ := newTestPrompter("a\nb\nc\n")

	options := []string{"alpha", "beta"}
	_, err := Pick(p, "Choose:", options, func(s string) string { return s })
	if err == nil {
		t.Fatal("Pick() expected error after 3 bad attempts, got nil")
	}
}

func TestPick_UsesLabelFn(t *testing.T) {
	type cal struct {
		Name, Account string
	}
	p, out := newTestPrompter("1\n")

	options := []cal{
		{Name: "Work", Account: "alice@example.com"},
		{Name: "Home", Account: "alice@home.example"},
	}
	got, err := Pick(p, "Pick a calendar:", options, func(c cal) string {
		return c.Name + "  (" + c.Account + ")"
	})
	if err != nil {
		t.Fatalf("Pick() error: %v", err)
	}
	if got.Name != "Work" {
		t.Errorf("Pick() = %+v, want Work", got)
	}
	if !strings.Contains(out.String(), "Work  (alice@example.com)") {
		t.Errorf("expected labelFn output in prompt, got %q", out.String())
	}
}
