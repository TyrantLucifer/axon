package configstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/TyrantLucifer/axon/internal/config"
)

var (
	locksMu sync.Mutex
	locks   = make(map[string]*sync.Mutex)
)

func lockForPath(path string) *sync.Mutex {
	key := filepath.Clean(path)
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	locksMu.Lock()
	defer locksMu.Unlock()
	mu, ok := locks[key]
	if !ok {
		mu = &sync.Mutex{}
		locks[key] = mu
	}
	return mu
}

// Update locks path, loads the latest config.json from disk (or config.Default() if missing),
// applies fn(&cfg), and atomically writes the updated config back via config.SaveFile.
func Update(path string, fn func(*config.Config) error) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("config path must not be empty")
	}
	mu := lockForPath(path)
	mu.Lock()
	defer mu.Unlock()

	cfg, err := config.LoadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg = config.Default()
		} else {
			return err
		}
	}
	if fn != nil {
		if err := fn(&cfg); err != nil {
			return err
		}
	}
	return config.SaveFile(path, cfg)
}
