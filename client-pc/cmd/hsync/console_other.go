//go:build !windows

package main

// attachParentConsole is a no-op outside Windows, where the GUI build never
// detaches from the terminal.
func attachParentConsole() {}
