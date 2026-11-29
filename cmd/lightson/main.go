package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/dev-zy23/LightsOn/cli"
	"golang.org/x/term"
)

func main() {
	signal.Ignore(syscall.SIGPIPE)
	options, err := cli.ParseOptions(os.Args[1:])
	if err != nil {
		fail(err)
	}
	if options.Help {
		fmt.Print(cli.HelpText)
		return
	}
	if options.ShowVersion {
		fmt.Println("LightsOn CLI " + cli.Version())
		return
	}
	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) && os.Getenv("TERM") != "dumb"
	settings, err := cli.LoadSettings(options.ConfigPath)
	if err != nil {
		fail(err)
	}
	if options.Mode == "add" || options.Mode == "remove" || options.Mode == "roots" {
		if err := cli.RunControlCommand(context.Background(), options, settings, os.Stdout); err != nil {
			fail(err)
		}
		return
	}
	options.Roots, err = cli.NormalizeRoots(options.Roots)
	if err != nil {
		fail(err)
	}
	if !interactive {
		options.Plain = true
	}
	if options.Interval > 0 {
		settings.SystemIntervalSeconds = options.Interval.Seconds()
	}
	if options.ProcessLimit != nil {
		settings.ProcessLimit = *options.ProcessLimit
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	if options.Duration > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, options.Duration)
		defer stop()
	}
	if err = cli.Run(ctx, cancel, options, settings); err != nil {
		fail(err)
	}
}

func fail(err error) { fmt.Fprintln(os.Stderr, "开灯：", err); os.Exit(1) }
