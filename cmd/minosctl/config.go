package main

import (
	"context"
	"fmt"
	"io"
	"slices"
)

// The verbs of minosctl config, by the help that explains them. The files
// and the verbs of "source" and of the texts keep a help of their own.
var (
	fileVerbs = []string{"validate", "render", "plan", "push", "pull", "convert", "delete"}
	textVerbs = []string{"format", "migrate"}
)

const configAbout = `minosctl config works on a cluster's configuration.

Configuration files (a cluster.yaml and its patches, kept in Git or anywhere else):
  minosctl config validate  check the files on this machine
  minosctl config render    write each machine's configuration, on this machine
  minosctl config plan      show what a push would change
  minosctl config push      save the files in minosd
  minosctl config pull      write the files from minosd to a directory
  minosctl config convert   write files for a cluster that has none, or old ones
  minosctl config delete    delete the files in minosd; the cluster does not change

Where the configuration is managed:
  minosctl config source    show or change it: minosd, or Git through a CI token

The text of patches:
  minosctl config format    format the YAML
  minosctl config migrate   move the fields Talos 1.14 replaced to KubeNodeConfig

Each command explains its flags with -h. These are the former minosctl
describe, lead (now config source) and intent (rewrite is now migrate): the
old names still work.

Exit codes: 0 done; 1 refused or failed; 2 wrong usage (config plan
--detailed-exitcode: 2 when there is a change to make).`

func runConfig(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, configAbout)
		return 2
	}
	verb := args[0]
	switch {
	case slices.Contains(fileVerbs, verb):
		return runDescribe(ctx, args, stdout, stderr)
	case slices.Contains(textVerbs, verb):
		return runIntentFormat(ctx, verb, args[1:], stdout, stderr)
	case verb == "source":
		return runLead(ctx, args[1:], stdout, stderr)
	case verb == "-h" || verb == "--help" || verb == "help":
		fmt.Fprintln(stdout, configAbout)
		return 0
	}
	fmt.Fprintf(stderr, "minosctl config: unknown command %q\n\n%s\n", verb, configAbout)
	return 2
}

// runIntent is the former name of the two commands on a text: people's
// scripts call it.
func runIntent(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "rewrite" {
		args = append([]string{"migrate"}, args[1:]...)
	}
	if len(args) > 0 && !slices.Contains(textVerbs, args[0]) && args[0] != "-h" && args[0] != "--help" && args[0] != "help" {
		fmt.Fprintf(stderr, "minosctl intent: unknown command %q\n\n%s\n", args[0], configAbout)
		return 2
	}
	return runConfig(ctx, args, stdout, stderr)
}
