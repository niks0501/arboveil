package main

import (
	"os"

	"github.com/niks0501/arboveil/internal/cli"
)

func main() {
	r := cli.NewRunner()
	os.Exit(r.Run(os.Args[1:]))
}
