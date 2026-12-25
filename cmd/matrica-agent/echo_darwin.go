package main

import "syscall"

const (
	getTerminalAttributes = syscall.TIOCGETA
	setTerminalAttributes = syscall.TIOCSETA
)
