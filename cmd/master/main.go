// Command master is the DUX control plane entrypoint. It serves the API and
// control roles or runs schema migrations.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dux/internal/config"
	"dux/internal/master"
	"dux/internal/store"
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
	case "migrate":
		return runMigrate(args[1:], stdout, stderr)
	case "bootstrap-admin":
		return runBootstrapAdmin(args[1:], stdout, stderr)
	case "server":
		return runServer(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `DUX master %s

Usage:
  master server  [--role=all|api|controller|worker|gateway] [--config=FILE]
  master migrate [--config=FILE]
  master bootstrap-admin [--config=FILE] [--file=RESTRICTED_JSON]
  master version

Every role serves /livez, /readyz and the protected /api/v1/system/status
endpoint on server.listen. The "all" role is for development; production runs
each role as an independent process sharing the same metadata database.

Metadata database bootstrap (choose one backend per deployment):
  * MySQL 8.0+      dsn_file example: user:password@tcp(127.0.0.1:3306)/dux?charset=utf8mb4
  * PostgreSQL 14+  dsn_file example: postgres://user:password@127.0.0.1:5432/dux?sslmode=require
Steps:
  1. Create an empty logical database in MySQL or PostgreSQL.
  2. Write the DSN into a restricted file (mode 0600) and reference it with
     database.dsn_file in the config JSON.
  3. Run: master migrate --config /etc/dux/master.json
  4. Run: master bootstrap-admin --config /etc/dux/master.json --file /run/dux/admin.json
     (one-time restricted file with {"username":"admin","password":"..."};
      initial admin must rotate the password on first use)
  5. Run: master server --role=all --config /etc/dux/master.json
Secrets are never passed on the command line or printed in logs.
`, version.Version)
}

type serverFlags struct {
	configPath string
	role       string
}

func parseServerFlags(args []string, out io.Writer) (serverFlags, error) {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var sf serverFlags
	fs.StringVar(&sf.configPath, "config", "", "path to JSON config file")
	fs.StringVar(&sf.role, "role", "", "master role: all|api|controller|worker|gateway")
	if err := fs.Parse(args); err != nil {
		return sf, err
	}
	if fs.NArg() > 0 {
		return sf, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	return sf, nil
}

func runMigrate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath string
	fs.StringVar(&configPath, "config", "", "path to JSON config file")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "master migrate: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "master migrate: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	cfg, err := config.Load(config.LoadOptions{Path: configPath})
	if err != nil {
		fmt.Fprintf(stderr, "master migrate: %v\n", err)
		return 1
	}
	storeCfg, err := cfg.Database.StoreConfig()
	if err != nil {
		fmt.Fprintf(stderr, "master migrate: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db, err := store.Open(ctx, storeCfg)
	if err != nil {
		fmt.Fprintf(stderr, "master migrate: %v\n", err)
		return 1
	}
	defer db.Close()
	res, err := store.Migrate(ctx, db, storeCfg.Driver)
	if err != nil {
		fmt.Fprintf(stderr, "master migrate: %v\n", err)
		return 1
	}
	if len(res.Applied) == 0 {
		fmt.Fprintf(stdout, "migrations up to date (driver=%s, version=%d, applied=%d)\n", res.Driver, res.CurrentVersion, res.TotalApplied)
	} else {
		fmt.Fprintf(stdout, "migrations applied (driver=%s): %v (version=%d, total=%d)\n", res.Driver, res.Applied, res.CurrentVersion, res.TotalApplied)
	}
	return 0
}

func runBootstrapAdmin(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bootstrap-admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var configPath, adminFile string
	fs.StringVar(&configPath, "config", "", "path to JSON config file")
	fs.StringVar(&adminFile, "file", "", "restricted JSON file with username and password")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "master bootstrap-admin: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "master bootstrap-admin: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if adminFile == "" {
		fmt.Fprintln(stderr, "master bootstrap-admin: --file is required")
		return 2
	}
	cfg, err := config.Load(config.LoadOptions{Path: configPath})
	if err != nil {
		fmt.Fprintf(stderr, "master bootstrap-admin: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := master.BootstrapAdminFromFile(ctx, cfg, adminFile); err != nil {
		fmt.Fprintf(stderr, "master bootstrap-admin: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "initial administrator created; password rotation is required on first use")
	return 0
}

func runServer(args []string, stdout, stderr io.Writer) int {
	sf, err := parseServerFlags(args, stdout)
	if err != nil {
		fmt.Fprintf(stderr, "master server: %v\n", err)
		return 2
	}
	cfg, err := config.Load(config.LoadOptions{Path: sf.configPath, RoleFlag: sf.role})
	if err != nil {
		fmt.Fprintf(stderr, "master server: %v\n", err)
		return 1
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	app, err := master.NewApp(master.AppOptions{
		Config:  cfg,
		Version: version.Version,
		Logger:  logger,
	})
	if err != nil {
		fmt.Fprintf(stderr, "master server: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "master server: %v\n", err)
		return 1
	}
	return 0
}
