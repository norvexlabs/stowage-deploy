//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package ui

import "golang.org/x/sys/unix"

// echoOff turns the terminal fd's echo off, lines and signals kept, until restore; again turns
// it off once more (a shell may have set its own modes while the job was stopped).
func echoOff(fd int) (restore, again func(), err error) {
	t, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, nil, err
	}
	saved := *t
	t.Lflag &^= unix.ECHO
	t.Lflag |= unix.ICANON | unix.ISIG
	t.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, t); err != nil {
		return nil, nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, &saved) },
		func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, t) }, nil
}
