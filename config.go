package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
)

// config is everything the Operator can set, read from environment variables only.
type config struct {
	dataDir string // ACAR_DATA_DIR: holds every piece of server data
	listen  string // ACAR_LISTEN: host:port the HTTP server listens on
}

func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{
		dataDir: getenv("ACAR_DATA_DIR"),
		listen:  getenv("ACAR_LISTEN"),
	}
	if cfg.dataDir == "" {
		cfg.dataDir = "/data"
	}
	if cfg.listen == "" {
		cfg.listen = ":8080"
	}

	if _, port, err := net.SplitHostPort(cfg.listen); err != nil {
		return config{}, fmt.Errorf("invalid ACAR_LISTEN %q: want host:port, such as :8080 or 127.0.0.1:8080", cfg.listen)
	} else if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return config{}, fmt.Errorf("invalid ACAR_LISTEN %q: port must be a number between 0 and 65535", cfg.listen)
	}

	return cfg, nil
}

// prepareDataDir creates the data directory if needed and checks the server
// can write to it.
func prepareDataDir(dir string) error {
	if err := checkDataDir(dir); err != nil {
		return fmt.Errorf("invalid ACAR_DATA_DIR %q: %w", dir, err)
	}
	return nil
}

func checkDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Stat(dir); err != nil {
		return err
	} else if !info.IsDir() {
		return errors.New("not a directory")
	}
	probe, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return fmt.Errorf("not writable by the server (uid %d, gid %d): give it the folder, or set the container's user to the folder's owner: %w",
			os.Getuid(), os.Getgid(), err)
	}
	probe.Close()
	return os.Remove(probe.Name())
}
