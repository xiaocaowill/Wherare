package main

import (
	"os"

	"wherare/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
