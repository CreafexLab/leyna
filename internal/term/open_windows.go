//go:build windows

package term

import (
	"os"

	xterm "golang.org/x/term"
)

func openConsole() (*os.File, *os.File) {
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, nil
	}
	if !xterm.IsTerminal(int(in.Fd())) {
		in.Close()
		return nil, nil
	}
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		in.Close()
		return nil, nil
	}
	return in, out
}
