package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	flags, showVersion, rest, err := parseArgs(os.Args[1:])
	if err != nil {
		if errors.Is(err, errHelp) {
			printUsage()
			return 0
		}
		fmt.Fprintf(os.Stderr, "tug: %v\n", err)
		printUsage()
		return 1
	}

	if showVersion {
		fmt.Println("tug", version)
		return 0
	}

	if len(rest) == 0 {
		printUsage()
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	switch rest[0] {
	case "name":
		if len(rest) != 1 {
			err = errors.New("name takes no arguments")
			break
		}
		var e env
		e, err = configure(ctx, flags, false)
		if err == nil {
			fmt.Println(e.name)
		}
	case "up":
		err = handleUp(ctx, flags, rest[1:])
	case "down":
		err = handleDown(ctx, flags, rest[1:])
	case "ps":
		err = handlePs(ctx, flags, rest[1:])
	case "prune":
		err = handlePrune(ctx)
	default:
		err = passthrough(ctx, flags, rest)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "tug: %v\n", err)
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `tug - Docker Compose with auto-routing

Usage:
  tug [-f <file>] [--override <file>]... <command> [args...]

Commands:
  name     Print the project name without starting containers
  up       Start services with Traefik routing and deterministic ports
  down     Stop services
  ps       Show services with URLs and port mappings (--json for JSON output)
  prune    Stop and remove the Traefik container and tug network

Any other command is forwarded to docker compose as-is.
  e.g.  tug logs -f api
        tug exec db psql

Flags:
  -f, --file       Specify compose file (default: auto-detect)
  --override       Layer an additional override file (repeatable)
  --version, -v    Print version
  -h, --help       Show this help
`)
}
