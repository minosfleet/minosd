//go:build devtool

// Command json-string reads one JSON string on standard input and writes
// its text, so that build/chart/render-test.sh reads a value the chart
// rendered with toJson as the hub reads the file it becomes.
//
// It is a development command: it builds only under the tag devtool.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
)

func main() {
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "json-string:", err)
		os.Exit(1)
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		fmt.Fprintln(os.Stderr, "json-string: not one JSON string:", err)
		os.Exit(1)
	}
	fmt.Print(s)
}
