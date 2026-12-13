package main

import (
	"fmt"
	"io"

	"github.com/Jaws-Platform/core"
)

const banner = `       __    ___     _       __   _____
      / /   /   |   | |     / /  / ___/             .-|
 __  / /   / /| |   | | /| / /   \__ \            .'  |
/ /_/ /   / ___ |   | |/ |/ /   ___/ /          .'    |
\____/   /_/  |_|   |__/|__/   /____/     ~~~.-'~~~~~~~\~~~`

func printHelp(out io.Writer, usage string) {
	fmt.Fprintf(out, `%s

%s

Options:
  -h, --help   Show this help
  --version    Show the JAWS Core version

Use version --short to print just the version number.
`, banner, usage)
}

func runVersion(args []string, out, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		fmt.Fprintf(out, "%s\n\nJAWS Core v%s\n", banner, core.Version())
	case len(args) == 1 && args[0] == "--short":
		fmt.Fprintln(out, core.Version())
	default:
		fmt.Fprintln(stderr, "version accepts only the optional --short flag")
		return 2
	}
	return 0
}
