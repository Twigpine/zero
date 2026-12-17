package main

import "os"

var version string

func main() {
	if len(os.Args) != 2 || os.Args[1] != "--version" {
		os.Exit(2)
	}
	if _, err := os.Stdout.WriteString("zero " + version + "\r\n"); err != nil {
		os.Exit(1)
	}
}
