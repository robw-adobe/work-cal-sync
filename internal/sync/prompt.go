//go:build darwin

package sync

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"
)

// promptScannerBufferSize is the maximum line length the prompt scanner
// will accept. The default bufio.Scanner buffer (64 KiB) is too small for
// users who paste long URLs or tokens, so we raise it to 1 MiB.
const promptScannerBufferSize = 1024 * 1024

// Prompter is a small helper for interactive command-line prompts. It
// reads lines from an io.Reader (wrapped in a bufio.Scanner) and writes
// prompts to an io.Writer, which lets tests inject canned input/output
// streams without touching the real stdin/stdout.
type Prompter struct {
	in  *bufio.Scanner
	out io.Writer
	// readPassword reads a password without echoing. It is a function so
	// tests can replace it with a stub.
	readPassword func(prompt string) (string, error)
}

// NewPrompter returns a Prompter that reads from in and writes to out.
// The default password reader uses golang.org/x/term.ReadPassword when
// stdin is a terminal, falling back to a plain scanner read otherwise so
// the wizard remains usable in piped/scripted contexts.
func NewPrompter(in io.Reader, out io.Writer) *Prompter {
	scanner := bufio.NewScanner(in)
	// Allow long pasted lines without truncation.
	scanner.Buffer(make([]byte, 0, 64*1024), promptScannerBufferSize)

	p := &Prompter{
		in:  scanner,
		out: out,
	}
	p.readPassword = p.defaultReadPassword
	return p
}

// WithPasswordReader replaces the password reader. It is intended for
// tests that need to feed canned passwords without touching the
// terminal.
func (p *Prompter) WithPasswordReader(fn func(prompt string) (string, error)) *Prompter {
	p.readPassword = fn
	return p
}

// defaultReadPassword reads a password. When stdin is a real terminal it
// uses term.ReadPassword (so the password is not echoed). Otherwise it
// reads a single line from the scanner so piped input still works.
func (p *Prompter) defaultReadPassword(prompt string) (string, error) {
	if _, err := fmt.Fprint(p.out, prompt); err != nil {
		return "", err
	}
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		// ReadPassword swallows the trailing newline; emit one so the
		// next prompt starts on its own line.
		_, _ = fmt.Fprintln(p.out)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		return string(b), nil
	}
	return p.readLine()
}

// readLine reads a single line from the underlying scanner and returns
// it with surrounding whitespace trimmed. It distinguishes EOF from
// other read errors and surfaces both to the caller.
func (p *Prompter) readLine() (string, error) {
	if !p.in.Scan() {
		if err := p.in.Err(); err != nil {
			return "", fmt.Errorf("read input: %w", err)
		}
		return "", io.EOF
	}
	return strings.TrimSpace(p.in.Text()), nil
}

// Line writes the prompt and returns the next line of input with
// surrounding whitespace trimmed.
func (p *Prompter) Line(prompt string) (string, error) {
	if _, err := fmt.Fprint(p.out, prompt); err != nil {
		return "", err
	}
	return p.readLine()
}

// LineDefault writes "<prompt> [default <def>]: " and returns the user's
// response, falling back to def when the user just hits enter.
func (p *Prompter) LineDefault(prompt, def string) (string, error) {
	full := fmt.Sprintf("%s [default %s]: ", prompt, def)
	s, err := p.Line(full)
	if err != nil {
		return "", err
	}
	if s == "" {
		return def, nil
	}
	return s, nil
}

// Int reads an integer. Empty input returns def. On non-numeric input it
// reprompts up to three times and then returns the last parse error.
func (p *Prompter) Int(prompt string, def int) (int, error) {
	full := fmt.Sprintf("%s [default %d]: ", prompt, def)
	const maxAttempts = 3
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		s, err := p.Line(full)
		if err != nil {
			return 0, err
		}
		if s == "" {
			return def, nil
		}
		n, err := strconv.Atoi(s)
		if err == nil {
			return n, nil
		}
		lastErr = err
		if _, werr := fmt.Fprintf(p.out, "Not a number: %q. Try again.\n", s); werr != nil {
			return 0, werr
		}
	}
	if lastErr == nil {
		lastErr = errors.New("invalid integer input")
	}
	return 0, lastErr
}

// Password reads a password without echoing using the configured
// password reader.
func (p *Prompter) Password(prompt string) (string, error) {
	return p.readPassword(prompt)
}

// Confirm prompts for a yes/no answer. Empty input returns def. The
// strings y, yes, n, no are accepted (case-insensitive); anything else
// causes a re-prompt up to three times.
func (p *Prompter) Confirm(prompt string, def bool) (bool, error) {
	suffix := "[y/N]"
	if def {
		suffix = "[Y/n]"
	}
	full := fmt.Sprintf("%s %s: ", prompt, suffix)
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		s, err := p.Line(full)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(s) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		if _, werr := fmt.Fprintf(p.out, "Please answer yes or no (got %q).\n", s); werr != nil {
			return false, werr
		}
	}
	return false, fmt.Errorf("no valid yes/no answer after %d attempts", maxAttempts)
}

// Pick presents options as a numbered list and returns the selected
// option. labelFn produces the human-readable label for each option. The
// helper retries on invalid input and uses Go generics so the caller can
// supply any slice type.
func Pick[T any](p *Prompter, prompt string, options []T, labelFn func(T) string) (T, error) {
	var zero T
	if len(options) == 0 {
		return zero, errors.New("pick: no options provided")
	}

	if _, err := fmt.Fprintln(p.out); err != nil {
		return zero, err
	}
	if _, err := fmt.Fprintln(p.out, prompt); err != nil {
		return zero, err
	}
	for i, opt := range options {
		if _, err := fmt.Fprintf(p.out, "  %d) %s\n", i+1, labelFn(opt)); err != nil {
			return zero, err
		}
	}

	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		s, err := p.Line("Enter number: ")
		if err != nil {
			return zero, err
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(options) {
			return options[n-1], nil
		}
		if _, werr := fmt.Fprintf(p.out, "  Please enter a number between 1 and %d.\n", len(options)); werr != nil {
			return zero, werr
		}
	}
	return zero, fmt.Errorf("no valid selection after %d attempts", maxAttempts)
}
