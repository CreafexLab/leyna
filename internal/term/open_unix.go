//go:build unix

package term

import (
	"os"

	xterm "golang.org/x/term"
)

func openConsole() (*os.File, *os.File) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, nil
	}
	if !xterm.IsTerminal(int(f.Fd())) {
		f.Close()
		return nil, nil
	}
	return f, f
}
