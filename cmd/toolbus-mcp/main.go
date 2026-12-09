package main

import (
	"fmt"
	"os"

	"github.com/tooldock/tooldock/internal/mcp"
)

func main() {
	if err := mcp.RunServeCLI("toolbus-mcp", os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "toolbus-mcp: %v\n", err)
		os.Exit(1)
	}
}
