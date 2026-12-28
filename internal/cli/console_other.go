//go:build !windows

package cli

// consoleState describes no console: only Windows opens one per program.
func consoleState() (interactive bool, processes int, parent string) { return false, 0, "" }
