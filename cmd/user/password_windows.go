//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// readPasswordHidden membaca satu baris password dari konsol tanpa
// echo (mematikan ENABLE_ECHO_INPUT selama pembacaan). Bila stdin
// bukan konsol (mis. pipe), baca biasa tanpa mematikan echo.
// Dipakai x/sys/windows (sudah dependensi langsung) — tanpa modul baru.
func readPasswordHidden(prompt string) (string, error) {
	fmt.Print(prompt)
	reader := stdinReader
	handle := windows.Handle(os.Stdin.Fd())
	var oldMode uint32
	if err := windows.GetConsoleMode(handle, &oldMode); err != nil {
		// Bukan konsol: baca biasa.
		line, scanErr := reader.ReadString('\n')
		fmt.Println()
		if errors.Is(scanErr, io.EOF) && strings.TrimSpace(line) != "" {
			scanErr = nil
		}
		return strings.TrimSpace(line), scanErr
	}
	newMode := oldMode &^ windows.ENABLE_ECHO_INPUT
	if err := windows.SetConsoleMode(handle, newMode); err != nil {
		line, scanErr := reader.ReadString('\n')
		fmt.Println()
		if errors.Is(scanErr, io.EOF) && strings.TrimSpace(line) != "" {
			scanErr = nil
		}
		return strings.TrimSpace(line), scanErr
	}
	defer func() {
		_ = windows.SetConsoleMode(handle, oldMode)
		fmt.Println()
	}()
	line, scanErr := reader.ReadString('\n')
	if errors.Is(scanErr, io.EOF) && strings.TrimSpace(line) != "" {
		scanErr = nil
	}
	return strings.TrimSpace(line), scanErr
}
