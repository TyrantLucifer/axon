package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupCLIEndToEndOfflineAndLocalCAS(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src-axon")
	if err := os.MkdirAll(filepath.Join(srcDir, "imported/macbook/codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "config.json"), []byte(`{"daemon":{"listen_addr":"127.0.0.1:7788"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "imported/macbook/codex/s1.jsonl"), []byte(`{"ok":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AXON_TEST_BACKUP_PASS", "cli-secret-passphrase")

	// 1. Offline export -> import round-trip via CLI.
	archivePath := filepath.Join(t.TempDir(), "migrate.tar.zst.enc")
	if err := execBackupCommand(ctx, []string{
		"export", "--data-dir", srcDir, "-o", archivePath, "--encrypt", "--passphrase-env", "AXON_TEST_BACKUP_PASS",
	}); err != nil {
		t.Fatalf("cli export: %v", err)
	}
	dstArchiveDir := filepath.Join(t.TempDir(), "dst-archive")
	if err := execBackupCommand(ctx, []string{
		"import", "--data-dir", dstArchiveDir, "--passphrase-env", "AXON_TEST_BACKUP_PASS", archivePath,
	}); err != nil {
		t.Fatalf("cli import: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstArchiveDir, "imported/macbook/codex/s1.jsonl")); err != nil {
		t.Fatalf("expected imported session restored via cli import: %v", err)
	}

	// 1b. Flags AFTER positional arg (documented CLI syntax): `import <archive> --dry-run --data-dir ...`
	// must actually honor --dry-run and leave target completely untouched!
	dryDstDir := filepath.Join(t.TempDir(), "dry-dst")
	if err := os.MkdirAll(dryDstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dryDstDir, "sentinel.txt"), []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execBackupCommand(ctx, []string{
		"import", archivePath, "--dry-run", "--data-dir", dryDstDir, "--passphrase-env", "AXON_TEST_BACKUP_PASS",
	}); err != nil {
		t.Fatalf("cli import trailing flags dry-run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dryDstDir, "imported/macbook/codex/s1.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("dry-run with trailing flags unexpectedly modified target dir!")
	}
	if raw, err := os.ReadFile(filepath.Join(dryDstDir, "sentinel.txt")); err != nil || string(raw) != "untouched" {
		t.Fatalf("dry-run unexpectedly altered sentinel.txt: %q err=%v", string(raw), err)
	}

	// 1c. Reject unexpected trailing positional arguments.
	if err := execBackupCommand(ctx, []string{
		"import", archivePath, "extra-arg", "--dry-run", "--data-dir", dryDstDir, "--passphrase-env", "AXON_TEST_BACKUP_PASS",
	}); err == nil {
		t.Fatal("expected error for unexpected extra positional argument")
	}

	// 2. Target add -> test -> push -> snapshots -> verify -> restore -> prune via CLI.
	repoDir := t.TempDir()
	if err := execBackupCommand(ctx, []string{
		"target", "add", "nas", "--data-dir", srcDir, "--type", "local", "--path", repoDir,
		"--encrypt", "--passphrase-env", "AXON_TEST_BACKUP_PASS",
	}); err != nil {
		t.Fatalf("cli target add: %v", err)
	}
	// Also test trailing flags on `target test <name> --data-dir <dir>`.
	if err := execBackupCommand(ctx, []string{
		"target", "test", "nas", "--data-dir", srcDir,
	}); err != nil {
		t.Fatalf("cli target test: %v", err)
	}
	if err := execBackupCommand(ctx, []string{
		"push", "--data-dir", srcDir, "--target", "nas",
	}); err != nil {
		t.Fatalf("cli push: %v", err)
	}
	if err := execBackupCommand(ctx, []string{
		"snapshots", "--data-dir", srcDir, "--target", "nas",
	}); err != nil {
		t.Fatalf("cli snapshots: %v", err)
	}
	if err := execBackupCommand(ctx, []string{
		"verify", "--data-dir", srcDir, "--target", "nas", "--read-data",
	}); err != nil {
		t.Fatalf("cli verify: %v", err)
	}

	// Configure target on a brand new host dataDir and restore from remote target.
	newHostDir := filepath.Join(t.TempDir(), "new-host-axon")
	if err := execBackupCommand(ctx, []string{
		"target", "add", "nas", "--data-dir", newHostDir, "--type", "local", "--path", repoDir,
		"--encrypt", "--passphrase-env", "AXON_TEST_BACKUP_PASS",
	}); err != nil {
		t.Fatalf("cli new host target add: %v", err)
	}
	if err := execBackupCommand(ctx, []string{
		"restore", "--data-dir", newHostDir, "--target", "nas", "--snapshot", "latest",
	}); err != nil {
		t.Fatalf("cli restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(newHostDir, "imported/macbook/codex/s1.jsonl")); err != nil {
		t.Fatalf("expected imported session restored via cli restore: %v", err)
	}
}
