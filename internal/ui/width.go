package ui

import (
	"os"

	"golang.org/x/term"
)

// termWidth is stderr's width, 100 when it cannot be read.
func termWidth() (int, error) {
	w, _, err := term.GetSize(int(os.Stderr.Fd()))
	if err != nil || w <= 0 {
		return 100, err
	}
	return w, nil
}
