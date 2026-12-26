package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"101cloud/backend/internal/platform"
	driver "github.com/go-sql-driver/mysql"
)

type commandOptions struct {
	command, path string
}

func commandConfig(args []string) (commandOptions, error) {
	var opts commandOptions
	if len(args) == 0 {
		return opts, errors.New("usage: backend {install|migrate|serve} [-c config-file]")
	}
	command := args[0]
	switch command {
	case "install", "migrate", "serve":
	default:
		return opts, errors.New("unknown command")
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	opts.command = command
	flags.Func("c", "configuration file", opts.setConfig)
	if err := flags.Parse(args[1:]); err != nil {
		return opts, errors.New("invalid arguments: expected " + command + " [-c config-file]")
	}
	if flags.NArg() != 0 {
		return opts, errors.New("unexpected positional arguments")
	}
	return opts, nil
}

func (opts *commandOptions) setConfig(path string) error {
	if opts.path != "" || path == "" {
		return errors.New("-c requires one nonempty file path")
	}
	opts.path = path
	return nil
}

// parseConfigFile accepts literal, single-line CLOUD_* assignments, not shell code.
// Error messages deliberately omit values, which may contain credentials.
func parseConfigFile(r io.Reader) (map[string]string, error) {
	values := make(map[string]string)
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, value, ok := strings.Cut(text, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		valid := ok && strings.HasPrefix(key, "CLOUD_") && len(key) > len("CLOUD_")
		for _, c := range key {
			if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
				valid = false
			}
		}
		if !valid {
			return nil, fmt.Errorf("invalid configuration assignment at line %d", line)
		}
		if _, exists := values[key]; exists {
			return nil, fmt.Errorf("duplicate configuration key at line %d", line)
		}
		if len(value) > 0 && (value[0] == '\'' || value[0] == '"') {
			if len(value) < 2 || value[len(value)-1] != value[0] {
				return nil, fmt.Errorf("unclosed configuration quote at line %d", line)
			}
			value = value[1 : len(value)-1]
		}
		if strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("invalid configuration value at line %d", line)
		}
		values[key] = value
	}
	if scanner.Err() != nil {
		return nil, errors.New("cannot read configuration file (maximum line size 64 KiB)")
	}
	return values, nil
}

func loadConfigFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open configuration file: %w", err)
	}
	defer file.Close()
	values, err := parseConfigFile(file)
	if err != nil {
		return err
	}
	for key, value := range values {
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set configuration key %s: %w", key, err)
		}
	}
	return nil
}

// databaseConfig selects administrative credentials only for explicit migrations.
// Keep the business configuration intact for serve and bind schema work to its
// database and endpoint, using the same endpoint comparison as install.
func databaseConfig(command string, cfg platform.Config, adminDSN string) (platform.Config, error) {
	if command != "migrate" || adminDSN == "" {
		return cfg, nil
	}
	app, err := driver.ParseDSN(cfg.DSN)
	if err != nil {
		return cfg, errors.New("invalid business MySQL DSN")
	}
	if app.DBName == "" {
		return cfg, errors.New("explicit business database name required")
	}
	admin, err := driver.ParseDSN(adminDSN)
	if err != nil {
		return cfg, errors.New("invalid administrative MySQL DSN")
	}
	if app.Net != admin.Net || app.Addr != admin.Addr {
		return cfg, errors.New("administrative and business DSNs must address the same MySQL endpoint")
	}
	if admin.DBName != "" && admin.DBName != app.DBName {
		return cfg, errors.New("administrative DSN database must match the business database")
	}
	admin.DBName = app.DBName
	cfg.DSN = admin.FormatDSN()
	return cfg, nil
}
