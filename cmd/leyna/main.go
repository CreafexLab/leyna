// Command leyna is a single executable containing the CLI, local web UI,
// Linux host daemon, shell-free container launcher, stdio MCP server and
// encrypted backup/restore commands.
package main

import (
	"os"

	"github.com/creafexlab/leyna/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
