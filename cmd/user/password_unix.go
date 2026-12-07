//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// readPasswordHidden membaca satu baris password dari terminal tanpa
// echo (menonaktifkan flag ECHO termios selama pembacaan). Bila stdin
// bukan terminal (mis. pipe), baca biasa tanpa mematikan echo.
func readPasswordHidden(prompt string) (string, error) {
	fmt.Print(prompt)
	reader := stdinReader
	fd := int(os.Stdin.Fd())
	oldState, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		// Bukan terminal: baca biasa.
		line, scanErr := reader.ReadString('\n')
		fmt.Println()
		if errors.Is(scanErr, io.EOF) && strings.TrimSpace(line) != "" {
			scanErr = nil
		}
		return strings.TrimSpace(line), scanErr
	}
	newState := *oldState
	newState.Lflag &^= unix.ECHO
	newState.Lflag |= unix.ICANON | unix.ISIG
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &newState); err != nil {
		line, scanErr := reader.ReadString('\n')
		fmt.Println()
		if errors.Is(scanErr, io.EOF) && strings.TrimSpace(line) != "" {
			scanErr = nil
		}
		return strings.TrimSpace(line), scanErr
	}
	defer func() {
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, oldState)
		fmt.Println()
	}()
	line, scanErr := reader.ReadString('\n')
	if errors.Is(scanErr, io.EOF) && strings.TrimSpace(line) != "" {
		scanErr = nil
	}
	return strings.TrimSpace(line), scanErr
}
