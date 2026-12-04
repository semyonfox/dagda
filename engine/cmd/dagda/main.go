package main

import (
	"os"

	"github.com/semyonfox/dagda/engine/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args)) }
