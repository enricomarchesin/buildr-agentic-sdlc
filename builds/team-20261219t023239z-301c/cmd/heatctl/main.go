// Command heatctl controls the heating of a home over MQTT.
//
// Operations (SPEC.md X1, documented in README.md):
//
//	heatctl run --config FILE [--runtime-dir DIR]
//	heatctl validate --config FILE
//	heatctl status [--runtime-dir DIR]
//	heatctl version
//
// Runtime output is JSON lines on standard output only; human diagnostics
// go to standard error, and every failure exits non-zero.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"heatctl/internal/app"
	"heatctl/internal/config"
	"heatctl/internal/logging"
	"heatctl/internal/mqtt"
)

// version is printed by `heatctl version`.
const version = "1.1.0"

// logFlushBudget is the time `run` gives the logger to flush its queued
// events after the stop path; together with the stop budget it stays within
// the 5 s R5 allows.
const logFlushBudget = 500 * time.Millisecond

func main() {
	// Ignore SIGPIPE before any output: a closed stdout pipe must not
	// terminate the process (L3, F8.AC2); the logging sink drops the event.
	signal.Ignore(syscall.SIGPIPE)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches one invocation and returns its exit status.
func run(argv []string, stdout, stderr io.Writer) int {
	if len(argv) == 0 {
		usage(stderr)
		return 1
	}
	switch argv[0] {
	case "run":
		return cmdRun(argv[1:], stdout, stderr)
	case "validate":
		return cmdValidate(argv[1:], stderr)
	case "status":
		return cmdStatus(argv[1:], stdout, stderr)
	case "version":
		fmt.Fprintf(stdout, "heatctl %s\n", version)
		return 0
	default:
		fmt.Fprintf(stderr, "heatctl: unknown operation %q\n", argv[0])
		usage(stderr)
		return 1
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage:
  heatctl run --config FILE [--runtime-dir DIR]
  heatctl validate --config FILE
  heatctl status [--runtime-dir DIR]
  heatctl version
`)
}

// cmdValidate checks a configuration file: silent on success, one stderr
// line per error and a non-zero exit otherwise (X1, F1).
func cmdValidate(argv []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "path to the YAML configuration file")
	if err := parseFlags(fs, argv, "validate", stderr); err != nil {
		return 1
	}
	if *cfgPath == "" {
		fmt.Fprintln(stderr, "validate: --config is required")
		return 1
	}
	_, errs := config.Load(*cfgPath)
	return reportConfigErrors(*cfgPath, errs, stderr)
}

// cmdRun validates the configuration first (X2: an invalid configuration
// never reaches the broker), then runs the controller in the foreground.
func cmdRun(argv []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "path to the YAML configuration file")
	runtimeDir := fs.String("runtime-dir", "", "directory for the status socket (default: the OS temp directory)")
	if err := parseFlags(fs, argv, "run", stderr); err != nil {
		return 1
	}
	if *cfgPath == "" {
		fmt.Fprintln(stderr, "run: --config is required")
		return 1
	}
	cfg, errs := config.Load(*cfgPath)
	if code := reportConfigErrors(*cfgPath, errs, stderr); code != 0 {
		return code
	}

	log := logging.New(stdout)
	ctrl := app.New(cfg, log, app.Options{RuntimeDir: *runtimeDir})
	broker := mqtt.NewClient(cfg, mqtt.Handlers{
		Device:       ctrl.OnDevice,
		Connected:    ctrl.OnConnected,
		Disconnected: ctrl.OnDisconnected,
	}, log)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)

	code, err := ctrl.Run(context.Background(), sig, broker)

	// Flush the log within the remaining stop budget.
	ctx, cancel := context.WithTimeout(context.Background(), logFlushBudget)
	defer cancel()
	log.Close(ctx)

	if err != nil {
		fmt.Fprintf(stderr, "heatctl run: %v\n", err)
		return 1
	}
	return code
}

// cmdStatus prints one status snapshot of the running controller (X1, F7).
func cmdStatus(argv []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	runtimeDir := fs.String("runtime-dir", "", "directory of the status socket (default: the OS temp directory)")
	if err := parseFlags(fs, argv, "status", stderr); err != nil {
		return 1
	}
	data, err := app.QueryStatus(*runtimeDir)
	if err != nil {
		fmt.Fprintf(stderr, "heatctl status: no controller is running or responding: %v\n", err)
		return 1
	}
	_, _ = stdout.Write(data)
	return 0
}

// parseFlags parses one operation's flags; usage errors are reported by the
// flag set on stderr and the caller exits non-zero.
func parseFlags(fs *flag.FlagSet, argv []string, op string, stderr io.Writer) error {
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", op, fs.Arg(0))
		fs.Usage()
		return errors.New("unexpected argument")
	}
	return nil
}

// reportConfigErrors prints every configuration error as one stderr line
// and returns the exit status: 0 when there is none.
func reportConfigErrors(path string, errs []error, stderr io.Writer) int {
	if len(errs) == 0 {
		return 0
	}
	for _, err := range errs {
		fmt.Fprintf(stderr, "%s\n", diagnostic(path, err))
	}
	return 1
}

// diagnostic formats one configuration error for the CLI. A load error is
// already in the "<path>: <I/O error>" form; parse errors carry the
// "<full-key-path>: <explanation>" or "line N: <syntax>" form and get the
// file path prefixed.
func diagnostic(path string, err error) string {
	var le *config.LoadError
	if errors.As(err, &le) {
		return err.Error()
	}
	return path + ": " + err.Error()
}
