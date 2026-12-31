package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// createSampleAxonDataDir populates a realistic ~/.axon layout including a live WAL SQLite DB,
// sessions, imported node histories, vault notes, relative symlinks, secrets, and ephemeral dirs.
func createSampleAxonDataDir(t *testing.T, root string) *sql.DB {
	t.Helper()
	mustWrite := func(rel, content string, mode os.FileMode, modTime time.Time) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		if !modTime.IsZero() {
			_ = os.Chtimes(p, modTime, modTime)
		}
	}

	oldTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	mustWrite("config.json", `{
  "daemon": {
    "listen_addr": "127.0.0.1:7788",
    "ssh_host": "old-devbox",
    "public_url": "http://old-devbox:7788"
  },
  "auth": {
    "mode": "token",
    "admin_token": "secret-admin-tok"
  },
  "feishu": {
    "bot": {
      "app_id": "cli_123",
      "app_secret": "secret-bot-key"
    }
  },
  "onecontext": {
    "vault_dir": "/home/olduser/.axon/vault",
    "skills_dir": "~/.axon/skills"
  }
}
`, 0o600, oldTime)
	mustWrite("providers.env", "OPENAI_API_KEY=sk-test-secret\n", 0o600, oldTime)
	mustWrite("providers.json", `{"providers":[{"id":"p1","auth":{"type":"bearer","api_key":"sk-nested-auth-secret"}}]}`, 0o600, oldTime)
	mustWrite("providers/backups/codex/auth.json", `{"api_key":"sk-backup-copy-secret"}`, 0o600, oldTime)
	mustWrite("feishu_user_token.json", `{"access_token":"u-secret"}`, 0o600, oldTime)
	mustWrite("vault/architecture.md", "---\nscope: corp\nkind: concept\n---\nAxon memory note\n", 0o600, oldTime)
	mustWrite("sessions/sess_1/events.jsonl", "{\"seq\":1,\"type\":\"user\",\"text\":\"hello\"}\n", 0o600, oldTime)
	mustWrite("imported/macbook/codex/session-abc.jsonl", strings.Repeat("{\"msg\":\"imported-history\"}\n", 100), 0o600, oldTime)
	mustWrite("agents/rsi.json", `{"id":"rsi","name":"RSI"}`, 0o600, oldTime)
	mustWrite("router/ROUTER.md", "# Router Manual\n", 0o600, oldTime)

	// Relative symlink inside router/ (mirrors real ~/.axon/router/AGENTS.md -> ROUTER.md).
	if err := os.Symlink("ROUTER.md", filepath.Join(root, "router", "AGENTS.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Ephemeral / excluded paths that must NEVER enter backups.
	mustWrite("worktrees/sess_1/huge.bin", "should-not-be-backed-up", 0o600, oldTime)
	mustWrite("upgrades/axond-v1.0.0", "old-binary", 0o755, oldTime)
	mustWrite("router/scratch/tmp.log", "scratch", 0o600, oldTime)
	mustWrite("upgrade_apply.lock", "", 0o600, oldTime)
	mustWrite("axond.log", "daemon logs", 0o600, oldTime)

	// Create a live WAL-mode SQLite DB with uncommitted WAL frames to verify hot VACUUM INTO.
	dbPath := filepath.Join(root, "axon.db")
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)", dbPath))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	schema := `
PRAGMA user_version = 2;
CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT, repo_path TEXT, mounts_json TEXT);
CREATE TABLE sessions (id TEXT PRIMARY KEY, status TEXT, repo_path TEXT, worktree_path TEXT, mounts_json TEXT);
CREATE TABLE session_summaries (session_id TEXT PRIMARY KEY, workdir TEXT);
CREATE TABLE node_tokens (id TEXT PRIMARY KEY, name TEXT, token TEXT);
CREATE TABLE nodes (id TEXT PRIMARY KEY, name TEXT);
INSERT INTO projects VALUES ('p1', 'Axon', '/home/olduser/projects/axon', '[{"name":"axon","path":"/home/olduser/projects/axon"}]');
INSERT INTO sessions VALUES ('sess_1', 'running', '/home/olduser/projects/axon', '` + filepath.Join(root, "worktrees", "sess_1") + `', '[{"name":"axon","path":"/home/olduser/projects/axon"}]');
INSERT INTO session_summaries VALUES ('sess_1', '/home/olduser/projects/axon');
INSERT INTO node_tokens VALUES ('tok1', 'macbook', 'sha256:abcdef');
INSERT INTO nodes VALUES ('node_mac', 'macbook');
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}
	return db
}

func TestExportAndImportFullMigrationWithEncryptionAndRemap(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "old-axon")
	liveDB := createSampleAxonDataDir(t, srcDir)
	defer liveDB.Close()

	// Write an additional WAL row right before hot export without closing liveDB.
	if _, err := liveDB.Exec(`INSERT INTO nodes VALUES ('node_linux', 'devbox2')`); err != nil {
		t.Fatalf("insert wal row: %v", err)
	}

	archivePath := filepath.Join(t.TempDir(), "axon-migrate.tar.zst.enc")
	expReport, err := ExportArchive(ctx, ExportOptions{
		DataDir:    srcDir,
		OutputPath: archivePath,
		Encrypt:    true,
		Passphrase: "migrate-passphrase",
	})
	if err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	if !expReport.Encrypted || expReport.FileCount < 8 || expReport.SymlinkCount != 1 {
		t.Fatalf("unexpected export report: %+v", expReport)
	}

	// Prepare target dir with existing local network config & target config to verify preservation.
	dstDir := filepath.Join(t.TempDir(), "new-axon")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "config.json"), []byte(`{
  "daemon": {
    "listen_addr": "0.0.0.0:8899",
    "ssh_host": "new-host",
    "public_url": "https://axon.new-host.example"
  }
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveTarget(dstDir, TargetConfig{Name: "new-local", Type: "local", Path: t.TempDir()}, true); err != nil {
		t.Fatal(err)
	}

	remaps, err := ParsePathRemaps([]string{"/home/olduser=/data00/newuser"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run must validate archive without modifying dstDir.
	dryReport, err := ImportArchive(ctx, archivePath, RestoreOptions{
		TargetDataDir: dstDir,
		Passphrase:    "migrate-passphrase",
		PathRemaps:    remaps,
		DryRun:        true,
	})
	if err != nil {
		t.Fatalf("ImportArchive(dry-run): %v", err)
	}
	if !dryReport.DryRun || dryReport.FilesRestored != expReport.FileCount {
		t.Fatalf("unexpected dry-run report: %+v", dryReport)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "axon.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry-run unexpectedly created axon.db")
	}

	// 2. Wrong passphrase fails cleanly.
	if _, err := ImportArchive(ctx, archivePath, RestoreOptions{
		TargetDataDir: dstDir,
		Passphrase:    "wrong-pass",
	}); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase, got %v", err)
	}

	// 3. Running daemon guard blocks restore unless --force.
	pidPath := filepath.Join(dstDir, "axond.pid")
	_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	if _, err := ImportArchive(ctx, archivePath, RestoreOptions{
		TargetDataDir: dstDir,
		Passphrase:    "migrate-passphrase",
	}); err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("expected running daemon guard error, got %v", err)
	}
	_ = os.Remove(pidPath)

	// 4. Full restore with path remapping & local network config preservation.
	impReport, err := ImportArchive(ctx, archivePath, RestoreOptions{
		TargetDataDir:          dstDir,
		Passphrase:             "migrate-passphrase",
		PathRemaps:             remaps,
		KeepLocalNetworkConfig: true,
		ClearStaleWorktrees:    true,
	})
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if impReport.PreviousBackupDir == "" || impReport.ClearedWorktrees != 1 || impReport.ResetRunningSessions != 1 || !impReport.PreservedLocalTargets {
		t.Fatalf("unexpected import report: %+v", impReport)
	}

	// Verify ephemeral dirs were NOT restored.
	for _, excluded := range []string{"worktrees", "upgrades", "router/scratch", "upgrade_apply.lock", "axond.log"} {
		if _, err := os.Stat(filepath.Join(dstDir, filepath.FromSlash(excluded))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("excluded path %q should not exist after restore", excluded)
		}
	}

	// Verify imported/ preserved exact content & mtime for NodeMesh zero-resync.
	srcImpInfo, _ := os.Stat(filepath.Join(srcDir, "imported/macbook/codex/session-abc.jsonl"))
	dstImpInfo, err := os.Stat(filepath.Join(dstDir, "imported/macbook/codex/session-abc.jsonl"))
	if err != nil {
		t.Fatalf("imported session missing: %v", err)
	}
	if dstImpInfo.Size() != srcImpInfo.Size() || !dstImpInfo.ModTime().UTC().Equal(srcImpInfo.ModTime().UTC()) {
		t.Fatalf("imported metadata changed: size %d vs %d, mtime %v vs %v",
			dstImpInfo.Size(), srcImpInfo.Size(), dstImpInfo.ModTime(), srcImpInfo.ModTime())
	}

	// Verify secrets were restored intact (full primary migration).
	envRaw, err := os.ReadFile(filepath.Join(dstDir, "providers.env"))
	if err != nil || !strings.Contains(string(envRaw), "sk-test-secret") {
		t.Fatalf("providers.env not restored cleanly: %q err=%v", string(envRaw), err)
	}

	// Verify relative symlink preserved.
	linkTarget, err := os.Readlink(filepath.Join(dstDir, "router", "AGENTS.md"))
	if err != nil || linkTarget != "ROUTER.md" {
		t.Fatalf("symlink mismatch: target=%q err=%v", linkTarget, err)
	}

	// Verify local network config preserved + onecontext path remapped.
	cfgRaw, _ := os.ReadFile(filepath.Join(dstDir, "config.json"))
	cfgStr := string(cfgRaw)
	if !strings.Contains(cfgStr, "0.0.0.0:8899") || !strings.Contains(cfgStr, "/data00/newuser/.axon/vault") {
		t.Fatalf("config.json post-restore mismatch:\n%s", cfgStr)
	}

	// Verify local target config survived restore.
	if _, err := GetTarget(dstDir, "new-local"); err != nil {
		t.Fatalf("expected new-local target preserved: %v", err)
	}

	// Verify restored SQLite DB: WAL row intact, paths remapped, worktree cleared, running -> idle, node_tokens intact.
	restoredDB, err := sql.Open("sqlite", filepath.Join(dstDir, "axon.db"))
	if err != nil {
		t.Fatalf("open restored sqlite: %v", err)
	}
	defer restoredDB.Close()

	var nodeCount int
	if err := restoredDB.QueryRow(`SELECT COUNT(*) FROM nodes`).Scan(&nodeCount); err != nil || nodeCount != 2 {
		t.Fatalf("expected 2 nodes (including hot WAL row), got %d err=%v", nodeCount, err)
	}
	var token string
	if err := restoredDB.QueryRow(`SELECT token FROM node_tokens WHERE id = 'tok1'`).Scan(&token); err != nil || token != "sha256:abcdef" {
		t.Fatalf("node_token lost: %q err=%v", token, err)
	}
	var status, repoPath, wtPath, mountsJSON string
	if err := restoredDB.QueryRow(`SELECT status, repo_path, worktree_path, mounts_json FROM sessions WHERE id = 'sess_1'`).
		Scan(&status, &repoPath, &wtPath, &mountsJSON); err != nil {
		t.Fatalf("query restored session: %v", err)
	}
	if status != "idle" || repoPath != "/data00/newuser/projects/axon" || wtPath != "" || !strings.Contains(mountsJSON, "/data00/newuser/projects/axon") {
		t.Fatalf("unexpected restored session row: status=%q repo=%q wt=%q mounts=%q", status, repoPath, wtPath, mountsJSON)
	}
}

func TestCASIncrementalPushVerifyPruneAndRestore(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src-axon")
	liveDB := createSampleAxonDataDir(t, srcDir)
	defer liveDB.Close()

	storeDir := t.TempDir()
	st, err := NewLocalStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}

	const pass = "cas-e2e-passphrase"

	// 1. Initial full push (use 4KB chunk size to test multi-chunk dedup on small test fixtures).
	r1, err := PushSnapshot(ctx, st, PushOptions{
		DataDir:    srcDir,
		TargetName: "local-cas",
		Encrypt:    true,
		Passphrase: pass,
		ChunkSize:  4096,
	})
	if err != nil {
		t.Fatalf("PushSnapshot #1: %v", err)
	}
	if r1.ChunksUploaded == 0 || r1.FileCount < 8 {
		t.Fatalf("unexpected push #1 report: %+v", r1)
	}

	// 2. Second push with NO changes: all static files hit local cache and 0 data chunks for them upload.
	time.Sleep(15 * time.Millisecond)
	r2, err := PushSnapshot(ctx, st, PushOptions{
		DataDir:    srcDir,
		TargetName: "local-cas",
		Encrypt:    true,
		Passphrase: pass,
		ChunkSize:  4096,
	})
	if err != nil {
		t.Fatalf("PushSnapshot #2: %v", err)
	}
	if r2.ParentID != r1.SnapshotID {
		t.Fatalf("expected parent %q, got %q", r1.SnapshotID, r2.ParentID)
	}
	if r2.CacheHitFiles == 0 || r2.ChunksReused == 0 {
		t.Fatalf("expected cache hits and chunk reuse on push #2: %+v", r2)
	}
	if r2.ChunksUploaded >= r1.ChunksUploaded {
		t.Fatalf("expected far fewer uploaded chunks on unchanged push #2: #1=%d #2=%d", r1.ChunksUploaded, r2.ChunksUploaded)
	}

	// 3. Third push after appending to events.jsonl: only changed file chunks upload.
	time.Sleep(15 * time.Millisecond)
	evPath := filepath.Join(srcDir, "sessions/sess_1/events.jsonl")
	f, err := os.OpenFile(evPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{\"seq\":2,\"type\":\"assistant\",\"text\":\"incremental update\"}\n")
	_ = f.Close()

	r3, err := PushSnapshot(ctx, st, PushOptions{
		DataDir:    srcDir,
		TargetName: "local-cas",
		Encrypt:    true,
		Passphrase: pass,
		ChunkSize:  4096,
	})
	if err != nil {
		t.Fatalf("PushSnapshot #3: %v", err)
	}
	if r3.ChunksUploaded == 0 || r3.ChunksReused == 0 {
		t.Fatalf("expected incremental chunk upload + reuse on push #3: %+v", r3)
	}

	// 4. ListSnapshots returns 3 snapshots newest-first; wrong passphrase fails immediately.
	if _, err := ListSnapshots(ctx, st, "wrong-pass"); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase on ListSnapshots, got %v", err)
	}
	snaps, err := ListSnapshots(ctx, st, pass)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(snaps) != 3 || snaps[0].ID != r3.SnapshotID || snaps[2].ID != r1.SnapshotID {
		t.Fatalf("unexpected snapshots ordering: %+v", snaps)
	}

	// 5. VerifyRepo with readData=true verifies every chunk hash.
	ver, err := VerifyRepo(ctx, st, pass, true)
	if err != nil {
		t.Fatalf("VerifyRepo: %v", err)
	}
	if !ver.OK || ver.SnapshotsChecked != 3 || ver.ChunksVerified == 0 {
		t.Fatalf("unexpected verify report: %+v", ver)
	}

	// 6. PruneRepo keeping only latest 1 snapshot deletes 2 snapshots and GCs orphan chunks.
	pruneRep, err := PruneRepo(ctx, st, pass, PrunePolicy{KeepLast: 1})
	if err != nil {
		t.Fatalf("PruneRepo: %v", err)
	}
	if len(pruneRep.KeptSnapshots) != 1 || len(pruneRep.DeletedSnapshots) != 2 || pruneRep.DeletedChunks == 0 {
		t.Fatalf("unexpected prune report: %+v", pruneRep)
	}

	// Verify still passes after prune!
	verAfter, err := VerifyRepo(ctx, st, pass, true)
	if err != nil || !verAfter.OK || verAfter.SnapshotsChecked != 1 {
		t.Fatalf("verify after prune failed: %+v err=%v", verAfter, err)
	}

	// 7. Restore latest snapshot to a fresh target dir and confirm incremental line is present.
	dstDir := filepath.Join(t.TempDir(), "restored-from-cas")
	restRep, err := RestoreSnapshot(ctx, st, "latest", RestoreOptions{
		TargetDataDir:       dstDir,
		Passphrase:          pass,
		ClearStaleWorktrees: true,
	})
	if err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}
	if restRep.FilesRestored != r3.FileCount || restRep.SymlinksRestored != 1 {
		t.Fatalf("unexpected restore report: %+v", restRep)
	}
	evRestored, err := os.ReadFile(filepath.Join(dstDir, "sessions/sess_1/events.jsonl"))
	if err != nil || !bytes.Contains(evRestored, []byte("incremental update")) {
		t.Fatalf("restored events.jsonl missing incremental update: %q err=%v", string(evRestored), err)
	}

	// 8. Corrupt one chunk in store and confirm VerifyRepo(..., true) catches it.
	objs, _ := st.List(ctx, objectsPrefix)
	if len(objs) == 0 {
		t.Fatal("expected objects in store")
	}
	corruptData := []byte("corrupted-bytes-tampered")
	_ = st.Put(ctx, objs[0].Key, bytes.NewReader(corruptData), int64(len(corruptData)))
	verCorrupt, err := VerifyRepo(ctx, st, pass, true)
	if err != nil {
		t.Fatalf("VerifyRepo(corrupt): %v", err)
	}
	if verCorrupt.OK || len(verCorrupt.CorruptChunks) == 0 {
		t.Fatalf("expected VerifyRepo to detect tampered chunk: %+v", verCorrupt)
	}
}

func TestExcludeSecretsOptionAndPathValidation(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src-redact")
	liveDB := createSampleAxonDataDir(t, srcDir)
	defer liveDB.Close()

	bundle, err := CollectAssets(ctx, srcDir, CollectOptions{ExcludeSecrets: true})
	if err != nil {
		t.Fatalf("CollectAssets(ExcludeSecrets): %v", err)
	}
	defer bundle.Close()

	for _, a := range bundle.Assets {
		if a.Meta.RelPath == "providers.env" || a.Meta.RelPath == "feishu_user_token.json" || strings.HasPrefix(a.Meta.RelPath, "providers/backups/") {
			t.Fatalf("secret file %q should have been excluded", a.Meta.RelPath)
		}
		if a.Meta.RelPath == "config.json" {
			if bytes.Contains(a.InlineData, []byte("secret-admin-tok")) || bytes.Contains(a.InlineData, []byte("secret-bot-key")) {
				t.Fatalf("config.json secrets were not redacted: %s", string(a.InlineData))
			}
		}
		if a.Meta.RelPath == "providers.json" {
			if bytes.Contains(a.InlineData, []byte("sk-nested-auth-secret")) {
				t.Fatalf("providers.json auth.api_key was not redacted: %s", string(a.InlineData))
			}
		}
	}

	// Malformed providers.json must fail closed under --exclude-secrets rather than leaking raw plaintext.
	badDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(badDir, "providers.json"), []byte(`{invalid-json "api_key":"sk-leak"}`), 0o600)
	if _, err := CollectAssets(ctx, badDir, CollectOptions{ExcludeSecrets: true}); err == nil {
		t.Fatal("expected CollectAssets(ExcludeSecrets) to fail closed on unparseable providers.json")
	}

	// Path traversal & multi-hop symlink escape validation.
	for _, bad := range []string{"../etc/passwd", "/etc/passwd", "a/../../escape", "C:\\windows\\sys"} {
		if _, err := validateRestoreRelPath(bad); err == nil {
			t.Fatalf("expected validateRestoreRelPath(%q) to fail", bad)
		}
	}
	if isSafeSymlinkTarget("router/AGENTS.md", "../../etc/passwd") {
		t.Fatal("expected escaping symlink to be rejected")
	}
	if !isSafeSymlinkTarget("router/AGENTS.md", "ROUTER.md") {
		t.Fatal("expected safe relative symlink to be accepted")
	}
	// Multi-hop symlink chain that individually looks safe but escapes when chained!
	badLinks := []deferredSymlink{
		{RelPath: "a/b/link1", LinkTarget: "../link2"},
		{RelPath: "a/link2", LinkTarget: "../.."},
	}
	if err := restoreDeferredSymlinks(t.TempDir(), badLinks); err == nil {
		t.Fatal("expected multi-hop escaping symlink chain to be rejected")
	}
}

func TestEncryptionDowngradeRejected(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src")
	liveDB := createSampleAxonDataDir(t, srcDir)
	defer liveDB.Close()

	st, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Initialize an unencrypted repo first.
	if _, err := PushSnapshot(ctx, st, PushOptions{DataDir: srcDir, Encrypt: false}); err != nil {
		t.Fatalf("initial plaintext push: %v", err)
	}

	// Attempting to push with Encrypt=true must refuse silent downgrade to plaintext.
	if _, err := PushSnapshot(ctx, st, PushOptions{DataDir: srcDir, Encrypt: true, Passphrase: "secret"}); !errors.Is(err, ErrEncryptionMismatch) {
		t.Fatalf("expected ErrEncryptionMismatch on push downgrade, got %v", err)
	}
	// Attempting to restore/list/verify/prune with RequireEncrypted=true must also fail closed.
	if _, err := RestoreSnapshot(ctx, st, "latest", RestoreOptions{TargetDataDir: t.TempDir(), Passphrase: "secret", RequireEncrypted: true}); !errors.Is(err, ErrEncryptionMismatch) {
		t.Fatalf("expected ErrEncryptionMismatch on restore downgrade, got %v", err)
	}
	if _, err := ListSnapshotsChecked(ctx, st, "secret", true); !errors.Is(err, ErrEncryptionMismatch) {
		t.Fatalf("expected ErrEncryptionMismatch on list downgrade, got %v", err)
	}
	if _, err := VerifyRepoChecked(ctx, st, "secret", false, true); !errors.Is(err, ErrEncryptionMismatch) {
		t.Fatalf("expected ErrEncryptionMismatch on verify downgrade, got %v", err)
	}
	if _, err := PruneRepo(ctx, st, "secret", PrunePolicy{KeepLast: 1, RequireEncrypted: true}); !errors.Is(err, ErrEncryptionMismatch) {
		t.Fatalf("expected ErrEncryptionMismatch on prune downgrade, got %v", err)
	}
}

func TestConcurrentPushAndPruneLockGuard(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src")
	liveDB := createSampleAxonDataDir(t, srcDir)
	defer liveDB.Close()

	st, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PushSnapshot(ctx, st, PushOptions{DataDir: srcDir, Encrypt: false}); err != nil {
		t.Fatalf("seed push: %v", err)
	}

	// Simulate an in-flight push holding an active cooperative lock lease.
	releasePush, err := acquireRepoLock(ctx, st, "push", "in-flight-snap")
	if err != nil {
		t.Fatalf("acquire push lock: %v", err)
	}
	if _, err := PruneRepo(ctx, st, "", PrunePolicy{KeepLast: 1}); !errors.Is(err, ErrRepoLocked) {
		t.Fatalf("expected PruneRepo to block with ErrRepoLocked during active push, got %v", err)
	}
	releasePush()

	// Simulate an in-flight prune holding an active lock lease -> PushSnapshot must block.
	releasePrune, err := acquireRepoLock(ctx, st, "prune", "in-flight-prune")
	if err != nil {
		t.Fatalf("acquire prune lock: %v", err)
	}
	if _, err := PushSnapshot(ctx, st, PushOptions{DataDir: srcDir, Encrypt: false}); !errors.Is(err, ErrRepoLocked) {
		t.Fatalf("expected PushSnapshot to block with ErrRepoLocked during active prune, got %v", err)
	}
	releasePrune()
}

func TestDaemonDetectionViaFlockAndHealthz(t *testing.T) {
	targetDir := t.TempDir()

	// 1. Advisory flock detection (covers systemd & direct axond launches without PID file).
	lock, err := AcquireDaemonLock(targetDir)
	if err != nil {
		t.Fatalf("AcquireDaemonLock: %v", err)
	}
	if err := CheckDaemonNotRunning(targetDir); err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("expected CheckDaemonNotRunning to detect axond.lock, got %v", err)
	}
	_ = lock.Close()
	if err := CheckDaemonNotRunning(targetDir); err != nil {
		t.Fatalf("expected CheckDaemonNotRunning to succeed after lock close, got %v", err)
	}

	// 2. HTTP /healthz detection (catches older running axond instances without axond.lock).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "data_dir": targetDir})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	listenAddr := strings.TrimPrefix(srv.URL, "http://")
	_ = os.WriteFile(filepath.Join(targetDir, "config.json"), []byte(fmt.Sprintf(`{"daemon":{"listen_addr":%q}}`, listenAddr)), 0o600)
	if err := CheckDaemonNotRunning(targetDir); err == nil || !strings.Contains(err.Error(), "actively serving") {
		t.Fatalf("expected CheckDaemonNotRunning to detect live /healthz server, got %v", err)
	}
}

func TestSymlinkedDataDirFullBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	realDir := filepath.Join(t.TempDir(), "real-axon-disk")
	liveDB := createSampleAxonDataDir(t, realDir)
	defer liveDB.Close()

	linkDir := filepath.Join(t.TempDir(), "symlink-axon")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("create symlink data dir: %v", err)
	}

	archivePath := filepath.Join(t.TempDir(), "symlink-export.tar.zst")
	rep, err := ExportArchive(ctx, ExportOptions{
		DataDir:    linkDir,
		OutputPath: archivePath,
	})
	if err != nil {
		t.Fatalf("ExportArchive(symlink data dir): %v", err)
	}
	if rep.FileCount < 8 {
		t.Fatalf("expected all files under symlinked DataDir to be collected, got %d", rep.FileCount)
	}

	dstDir := filepath.Join(t.TempDir(), "restored-from-symlink")
	if _, err := ImportArchive(ctx, archivePath, RestoreOptions{TargetDataDir: dstDir}); err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "imported/macbook/codex/session-abc.jsonl")); err != nil {
		t.Fatalf("expected imported session restored from symlinked DataDir: %v", err)
	}
}
