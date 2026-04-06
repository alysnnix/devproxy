package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: devproxy <command>")
		fmt.Fprintln(os.Stderr, "commands: daemon, status, cleanup, doctor, windows-setup, windows-cleanup")
		os.Exit(1)
	}

	switch os.Args[1] {
	case "daemon":
		fmt.Println("devproxy daemon starting...")
	case "status":
		fmt.Println("devproxy status")
	case "cleanup":
		fmt.Println("devproxy cleanup")
	case "doctor":
		fmt.Println("devproxy doctor")
	case "windows-setup":
		fmt.Println("devproxy windows-setup")
	case "windows-cleanup":
		fmt.Println("devproxy windows-cleanup")
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		os.Exit(1)
	}
}
