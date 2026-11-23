// Command o-gh is the family's GitHub PR tool: the PRs TUI (Mine, My
// Reviews, On-call, Watched, Ignored) and the signals it sends into the
// mtm inbox, through the gh CLI.
//
//	o-gh [view] [--smoke]                  the PRs TUI
//	o-gh pr list|mine|reviews|oncall|watched|ignored|show|open|watch|ignore|... [--target PR]
//	o-gh collection list|show|open
//	o-gh signals [--dry-run]               push new review requests and CI changes to mtm inbox
//	o-gh oncall                            show on-call status
//	o-gh catalog|query|capabilities        Matomeru extension protocol
package main

import (
	"context"
	"io"
	"os"

	"ofam.dev/oden"
)

func main() {
	os.Exit(oden.Report(os.Stderr, progName(), Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)))
}

// progName is how messages name this command: the word under the parent
// oden app that ran it, else the bin name.
func progName() string {
	if parent := os.Getenv("ODEN_PARENT"); parent != "" {
		return parent + " gh"
	}
	return "o-gh"
}

// Main runs one invocation.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return run(newTool(stdin, stdout, stderr), args)
}

// run runs one invocation on t (tests pass a Tool with fakes).
func run(t *Tool, args []string) error {
	return buildApp(t, args).Run(context.Background())
}
