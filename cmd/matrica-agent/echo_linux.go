package main

import "syscall"

const (
	getTerminalAttributes = syscall.TCGETS
	setTerminalAttributes = syscall.TCSETS
)
