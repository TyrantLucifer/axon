package configstore

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/TyrantLucifer/axon/internal/config"
)

func TestUpdateCreatesAndPreservesConcurrentUpdates(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")

	// Initial update creates from default config when file does not exist.
	if err := Update(cfgPath, func(cfg *config.Config) error {
		cfg.Feishu.Bot.AppID = "cli_initial"
		return nil
	}); err != nil {
		t.Fatalf("initial Update failed: %v", err)
	}

	// Concurrent updates touching disjoint fields must not lose each other's changes or race on temp files.
	var wg sync.WaitGroup
	errCh := make(chan error, 4)

	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := Update(cfgPath, func(cfg *config.Config) error {
				cfg.Dream.Hour = 4
				cfg.Dream.Minute = 15
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("dream update: %w", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := Update(cfgPath, func(cfg *config.Config) error {
				cfg.Utility.Model = "claude-haiku"
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("utility update: %w", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := Update(cfgPath, func(cfg *config.Config) error {
				cfg.SuperRouting.BrainWorker = "codex"
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("super update: %w", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := Update(cfgPath, func(cfg *config.Config) error {
				cfg.Feishu.Bot.OwnerOpenID = "ou_owner_42"
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("feishu update: %w", err)
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	got, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFile after concurrent updates failed: %v", err)
	}
	if got.Feishu.Bot.AppID != "cli_initial" {
		t.Fatalf("lost AppID: got %q", got.Feishu.Bot.AppID)
	}
	if got.Feishu.Bot.OwnerOpenID != "ou_owner_42" {
		t.Fatalf("lost OwnerOpenID: got %q", got.Feishu.Bot.OwnerOpenID)
	}
	if got.Dream.Hour != 4 || got.Dream.Minute != 15 {
		t.Fatalf("lost Dream update: got %+v", got.Dream)
	}
	if got.Utility.Model != "claude-haiku" {
		t.Fatalf("lost Utility update: got %+v", got.Utility)
	}
	if got.SuperRouting.BrainWorker != "codex" {
		t.Fatalf("lost SuperRouting update: got %+v", got.SuperRouting)
	}
}
