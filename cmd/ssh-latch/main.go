package main

import (
	"os"

	"ssh-latch.local/internal/latch"
)

var version = "dev"

func main() {
	os.Exit(latch.Main(version, ""))
}
