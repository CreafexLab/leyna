// Package term provides terminal prompts. Confirmation input is read from
// the controlling terminal (/dev/tty), so piping data into stdin cannot
// answer a confirmation.
package term

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	xterm "golang.org/x/term"

	"github.com/creafexlab/leyna/internal/errs"
)

// TTY is a core.Prompter backed by the controlling terminal.
type TTY struct {
	once sync.Once
	in   *os.File
	out  *os.File
	rd   *bufio.Reader
	// Out receives notices (stderr).
	Out io.Writer
	// Disabled forces non-interactive behavior (e.g. --non-interactive).
	Disabled bool
}

// New returns a prompter writing notices to stderr.
func New() *TTY { return &TTY{Out: os.Stderr} }

func (t *TTY) open() {
	t.once.Do(func() {
		if t.Disabled || !xterm.IsTerminal(int(os.Stderr.Fd())) {
			return
		}
		in, out := openConsole()
		if in == nil || out == nil {
			return
		}
		t.in = in
		t.out = out
		t.rd = bufio.NewReader(in)
	})
}

// Interactive implements core.Prompter.
func (t *TTY) Interactive() bool { t.open(); return t.in != nil }

// Notice implements core.Prompter.
func (t *TTY) Notice(msg string) { fmt.Fprintln(t.Out, msg) }

func (t *TTY) line(prompt string) (string, error) {
	t.open()
	if t.in == nil {
		return "", errs.New(errs.Usage, "confirmation requires an interactive terminal")
	}
	fmt.Fprint(t.out, prompt)
	s, err := t.rd.ReadString('\n')
	if err != nil {
		return "", errs.New(errs.Cancelled, "no confirmation received")
	}
	return strings.TrimRight(s, "\r\n"), nil
}

// Confirm implements core.Prompter.
func (t *TTY) Confirm(q string) (bool, error) {
	s, err := t.line(q + " [y/N] ")
	if err != nil {
		return false, err
	}
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "y" || s == "yes", nil
}

// ConfirmDefaultYes asks a yes/no question that defaults to yes (fail closed).
func (t *TTY) ConfirmDefaultYes(q string) (bool, error) {
	s, err := t.line(q + " [Y/n] ")
	if err != nil {
		return true, err
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "n" || s == "no" {
		return false, nil
	}
	return true, nil
}

// Ask prompts for a single line of text, returning defaultVal when the user
// enters an empty line.
func (t *TTY) Ask(q, defaultVal string) (string, error) {
	p := q + ": "
	if defaultVal != "" {
		p = fmt.Sprintf("%s [%s]: ", q, defaultVal)
	}
	s, err := t.line(p)
	if err != nil {
		return "", err
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return defaultVal, nil
	}
	return s, nil
}

// ConfirmTyped implements core.Prompter.
func (t *TTY) ConfirmTyped(q, expected string) error {
	s, err := t.line(q + ": ")
	if err != nil {
		return err
	}
	if strings.TrimSpace(s) != expected {
		return errs.New(errs.Cancelled, "confirmation did not match; nothing was changed")
	}
	return nil
}

// ReadSecret reads a hidden value from the terminal. It preserves the value
// exactly, except for the terminating newline.
func (t *TTY) ReadSecret(prompt string) (string, error) {
	t.open()
	if t.in == nil {
		return "", errs.New(errs.Usage, "hidden input requires a terminal").WithHint("use --stdin for automation")
	}
	fmt.Fprint(t.out, prompt)
	b, err := xterm.ReadPassword(int(t.in.Fd()))
	fmt.Fprintln(t.out)
	if err != nil {
		return "", errs.New(errs.Cancelled, "input cancelled")
	}
	return string(b), nil
}

// Close releases the terminal.
func (t *TTY) Close() {
	if t.in != nil {
		t.in.Close()
	}
	if t.out != nil && t.out != t.in {
		t.out.Close()
	}
}

// Scripted is a non-terminal prompter for tests.
type Scripted struct {
	Answers []string
	Notices []string
	Tty     bool
}

// Interactive implements core.Prompter.
func (s *Scripted) Interactive() bool { return s.Tty }

// Notice implements core.Prompter.
func (s *Scripted) Notice(m string) { s.Notices = append(s.Notices, m) }

func (s *Scripted) next() (string, error) {
	if len(s.Answers) == 0 {
		return "", errs.New(errs.Cancelled, "no scripted answer")
	}
	a := s.Answers[0]
	s.Answers = s.Answers[1:]
	return a, nil
}

// Confirm implements core.Prompter.
func (s *Scripted) Confirm(string) (bool, error) {
	a, err := s.next()
	return a == "y", err
}

// ConfirmDefaultYes implements fail-closed confirmation for tests.
func (s *Scripted) ConfirmDefaultYes(string) (bool, error) {
	a, err := s.next()
	if err != nil {
		return true, err
	}
	a = strings.ToLower(strings.TrimSpace(a))
	return a != "n" && a != "no", nil
}

// Ask returns the next scripted line, falling back to defaultVal on empty.
func (s *Scripted) Ask(_ string, defaultVal string) (string, error) {
	a, err := s.next()
	if err != nil {
		return "", err
	}
	a = strings.TrimSpace(a)
	if a == "" {
		return defaultVal, nil
	}
	return a, nil
}

// ConfirmTyped implements core.Prompter.
func (s *Scripted) ConfirmTyped(_ string, expected string) error {
	a, err := s.next()
	if err != nil {
		return err
	}
	if a != expected {
		return errs.New(errs.Cancelled, "confirmation did not match; nothing was changed")
	}
	return nil
}
