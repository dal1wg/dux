// Command minion is the DUX host agent entrypoint. It never holds platform
// metadata database credentials.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"dux/internal/config"
	"dux/internal/minion"
	"dux/internal/mtls"
	"dux/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "version", "-v", "--version":
		fmt.Fprintln(stdout, version.Version)
		return 0
	case "run":
		return runAgent(args[1:], stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `DUX minion %s

Usage:
  minion run [--config=FILE]
  minion version

The minion is an unprivileged host agent. It stores only local deduplication
and pending receipts in SQLite and never receives platform database
credentials. Configuration is strict JSON (unknown fields are rejected) with
host_id, gateway_addr, allowed_roots, cert_file, key_file, ca_file and
state_path.
`, version.Version)
}

func runAgent(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	fs.StringVar(&configPath, "config", "", "path to JSON config file")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "minion run: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "minion run: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	cfg, err := config.LoadMinion(config.LoadOptions{Path: configPath})
	if err != nil {
		fmt.Fprintf(stderr, "minion run: %v\n", err)
		return 1
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	serverName := cfg.GatewayAddr
	if host, _, splitErr := net.SplitHostPort(cfg.GatewayAddr); splitErr == nil {
		serverName = host
	}
	tlsCfg, err := mtls.ClientConfig(cfg.CertFile, cfg.KeyFile, cfg.CAFile, serverName)
	if err != nil {
		fmt.Fprintf(stderr, "minion run: %v\n", err)
		return 1
	}
	journal, err := minion.OpenJournal(cfg.StatePath)
	if err != nil {
		fmt.Fprintf(stderr, "minion run: %v\n", err)
		return 1
	}
	defer func() { _ = journal.Close() }()
	executor := minion.NewExecutor(journal)
	minion.RegisterDiscoveryAction(executor, cfg.AllowedRoots)
	client, err := minion.NewClient(minion.Config{
		HostID:       cfg.HostID,
		GatewayAddr:  cfg.GatewayAddr,
		AgentVersion: version.Version,
		Capabilities: cfg.Capabilities,
		TLSConfig:    tlsCfg,
		Logger:       logger,
		Executor:     executor,
	})
	if err != nil {
		fmt.Fprintf(stderr, "minion run: %v\n", err)
		return 1
	}
	logger.Info("minion started", "host_id", cfg.HostID, "gateway_addr", cfg.GatewayAddr, "version", version.Version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := client.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(stderr, "minion run: %v\n", err)
		return 1
	}
	logger.Info("minion stopped", "host_id", cfg.HostID)
	return 0
}
