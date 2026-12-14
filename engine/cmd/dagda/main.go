package main

import (
	"os"
	// --timezone needs the zone database, which Windows doesn't ship
	_ "time/tzdata"

	"github.com/semyonfox/dagda/engine/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args)) }
