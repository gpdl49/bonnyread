package main

import (
	"os"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/wasmbytes"
)

func main() {
	_, _ = os.Stdout.Write(wasmbytes.BonnyLoopWasm)
}