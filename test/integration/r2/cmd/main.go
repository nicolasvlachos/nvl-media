package main

import (
	"os"

	"github.com/nicolasvlachos/nvl-media/test/integration/r2"
)

func main() {
	if len(os.Args) != 2 || r2.Check(os.Args[1]) != nil {
		os.Exit(1)
	}
}
