//go:build windows

package main

import (
	"log"
	"os"
	"syscall"
)

// attachParentConsole re-attaches the process to the console of the shell that
// launched it.
//
// The GUI binary is linked as a Windows GUI application (-H=windowsgui), so it
// never allocates a console window of its own — launching it never shows a
// flashing console. CLI subcommands use this helper so that they still print to
// the invoking terminal.
func attachParentConsole() {
	// stdout is usable when it was inherited: a redirected file/pipe, or an
	// already attached console. Do not replace it in that case.
	if _, err := os.Stdout.Stat(); err == nil {
		return
	}

	const attachParentProcess = ^uintptr(0) // (DWORD)-1
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	attachConsole := kernel32.NewProc("AttachConsole")
	if r, _, _ := attachConsole.Call(attachParentProcess); r == 0 {
		return
	}

	con, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
	if err != nil {
		return
	}
	os.Stdout = con
	os.Stderr = con
	// The log package captures os.Stderr at init time, so point it at the
	// console handle explicitly.
	log.SetOutput(con)
}
