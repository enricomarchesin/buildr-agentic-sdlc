// Command heatctl controls the heating of a residential home through Shelly
// relays and MQTT sensors (SPEC.md).
//
// Usage:
//
//	heatctl run -config <path> [-socket <path>]   run the controller
//	heatctl validate -config <path>               check a configuration file
//	heatctl status [-socket <path>]               show the running controller
//	heatctl version                               print the version
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"heatctl/internal/app"
	"heatctl/internal/config"
)

// version is the build's version, set with -ldflags "-X main.version=...".
var version = "dev"

// The exit codes of the commands.
const (
	exitOK    = 0 // success
	exitError = 1 // a runtime failure, or status with no controller running
	exitUsage = 2 // wrong usage, or an invalid configuration file
)

const usageText = `usage: heatctl <command> [flags]

commands:
  run       -config <path> [-socket <path>]   run the controller in the foreground
  validate  -config <path>                    check a configuration file
  status    [-socket <path>]                  show the state of the running controller
  version                                     print the version

the default status socket is ` + app.DefaultSocketPath + `
`

func main() {
	os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr))
}

// execute dispatches one command line and returns the process exit code.
func execute(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return exitUsage
	}
	switch args[0] {
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "validate":
		return cmdValidate(args[1:], stderr)
	case "status":
		return cmdStatus(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, version)
		return exitOK
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
	fmt.Fprint(stderr, usageText)
	return exitUsage
}

// cmdRun starts the controller in the foreground (X1 run). An invalid
// configuration prints its errors and exits non-zero before any connection
// to the broker (X2).
func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "configuration file (required)")
	socket := fs.String("socket", app.DefaultSocketPath, "status socket path")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, err := loadConfig(*path, "run", stderr)
	if err != nil {
		return exitUsage
	}
	if err := app.Run(context.Background(), cfg, *socket, stdout); err != nil {
		fmt.Fprintf(stderr, "run: %v\n", err)
		return exitError
	}
	return exitOK
}

// cmdValidate checks a configuration file (X1 validate): it prints every
// error found and exits non-zero if there is any.
func cmdValidate(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "configuration file (required)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if _, err := loadConfig(*path, "validate", stderr); err != nil {
		return exitUsage
	}
	return exitOK
}

// cmdStatus shows the state of the running controller (X1 status). With no
// controller running it says so and exits non-zero (F7.AC2).
func cmdStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", app.DefaultSocketPath, "status socket path")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	snap, err := app.ReadStatus(*socket)
	if err != nil {
		fmt.Fprintln(stderr, "status: no controller is running")
		return exitError
	}
	fmt.Fprint(stdout, app.FormatStatus(snap))
	return exitOK
}

// loadConfig reads and validates the configuration file, printing every
// error it found, one per line, to stderr.
func loadConfig(path, command string, stderr io.Writer) (*config.Config, error) {
	if path == "" {
		fmt.Fprintf(stderr, "%s: -config is required\n", command)
		return nil, fmt.Errorf("-config is required")
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s:\n%v\n", command, path, err)
		return nil, err
	}
	return cfg, nil
}
