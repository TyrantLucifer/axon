package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/backup"
)

type backupMultiFlag []string

func (m *backupMultiFlag) String() string { return strings.Join(*m, ",") }
func (m *backupMultiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// parseInterleavedFlags allows flags to appear before or after positional arguments
// (e.g. `axon backup import archive.tar.zst --dry-run --remap-path /a=/b`), avoiding
// Go stdlib flag.FlagSet.Parse silently ignoring trailing flags after the first positional arg.
func parseInterleavedFlags(fs *flag.FlagSet, args []string) error {
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagArgs = append(flagArgs, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				continue
			}
			if !boolFlags[name] && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		posArgs = append(posArgs, a)
	}
	ordered := append(flagArgs, posArgs...)
	return fs.Parse(ordered)
}

func defaultBackupDataDir() string {
	if env := strings.TrimSpace(os.Getenv("AXON_DATA_DIR")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".axon"
	}
	return filepath.Join(home, ".axon")
}

func runBackup(args []string) {
	if len(args) == 0 {
		printBackupUsage()
		os.Exit(1)
	}
	if err := execBackupCommand(context.Background(), args); err != nil {
		fatalf("backup: %v", err)
	}
}

func execBackupCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("missing backup subcommand")
	}
	switch args[0] {
	case "-h", "--help", "help":
		printBackupUsage()
		return nil
	case "export":
		return runBackupExport(ctx, args[1:])
	case "import":
		return runBackupImport(ctx, args[1:])
	case "target", "targets":
		return runBackupTarget(ctx, args[1:])
	case "push":
		return runBackupPush(ctx, args[1:])
	case "snapshots", "ls":
		return runBackupSnapshots(ctx, args[1:])
	case "restore":
		return runBackupRestore(ctx, args[1:])
	case "verify":
		return runBackupVerify(ctx, args[1:])
	case "prune":
		return runBackupPrune(ctx, args[1:])
	case "schedule":
		return runBackupSchedule(args[1:])
	case "_apply-restore":
		return runBackupApplyRestore(ctx, args[1:])
	default:
		printBackupUsage()
		return fmt.Errorf("unknown backup subcommand %q", args[0])
	}
}

func printBackupUsage() {
	fmt.Println(`Axon Backup & Host Migration (Decoupled Storage)

Usage:
  axon backup <subcommand> [flags]

Offline Single-File Migration (Full Primary State by Default):
  axon backup export -o <file.tar.zst> [--encrypt] [--passphrase-env ENV] [--passphrase-file FILE]
                     [--data-dir DIR] [--exclude-imported] [--exclude-secrets] [--json]
  axon backup import <file.tar.zst> [--data-dir DIR] [--remap-path old=new]...
                     [--keep-local-network-config] [--keep-worktrees]
                     [--passphrase-env ENV] [--passphrase-file FILE] [--dry-run] [--force] [--json]

Pluggable Storage Targets (local | s3 [qiniu/gcs-s3/oss/cos/r2/tos/minio] | gcs | webdav | rclone | exec):
  axon backup target add <name> --type <local|s3|gcs|webdav|rclone|exec> [driver flags...] [--overwrite]
  axon backup target list [--data-dir DIR] [--json]
  axon backup target test <name> [--data-dir DIR]
  axon backup target remove <name> [--data-dir DIR]

Incremental Cloud/Local Snapshots (Content-Addressed Deduplication):
  axon backup push --target <name> [--data-dir DIR] [--concurrency 4] [--json]
  axon backup snapshots --target <name> [--data-dir DIR] [--json]
  axon backup restore --target <name> [--snapshot latest|<id>] [--remap-path old=new]...
                      [--keep-local-network-config] [--dry-run] [--force] [--json]
  axon backup verify --target <name> [--read-data] [--data-dir DIR] [--json]
  axon backup prune --target <name> [--keep-last 10] [--keep-daily 7] [--keep-weekly 4] [--dry-run] [--json]
  axon backup schedule [show | set --enable|--disable --cadence daily --hour 4 --minute 0 ...]`)
}

func resolveBackupPassphrase(direct, envName, filePath string) (string, error) {
	if direct != "" {
		return direct, nil
	}
	if env := strings.TrimSpace(envName); env != "" {
		if v := os.Getenv(env); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("passphrase environment variable %q is empty or unset", env)
	}
	if fp := strings.TrimSpace(filePath); fp != "" {
		if strings.HasPrefix(fp, "~/") {
			if h, err := os.UserHomeDir(); err == nil {
				fp = filepath.Join(h, fp[2:])
			}
		}
		raw, err := os.ReadFile(fp)
		if err != nil {
			return "", fmt.Errorf("read passphrase file %q: %w", fp, err)
		}
		if v := strings.TrimRight(string(raw), "\r\n"); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("passphrase file %q is empty", fp)
	}
	if v := os.Getenv("AXON_BACKUP_PASSPHRASE"); v != "" {
		return v, nil
	}
	return "", nil
}

func runBackupExport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup export", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	outPath := fs.String("o", "", "output archive path (e.g. axon-backup.tar.zst)")
	outLong := fs.String("output", "", "output archive path (alias for -o)")
	encrypt := fs.Bool("encrypt", false, "encrypt archive with client-side AES-256-GCM")
	passEnv := fs.String("passphrase-env", "", "env var containing backup passphrase")
	passFile := fs.String("passphrase-file", "", "file containing backup passphrase")
	excludeImported := fs.Bool("exclude-imported", false, "exclude imported/ external CLI history")
	excludeSecrets := fs.Bool("exclude-secrets", false, "exclude API keys & tokens (redacted export)")
	jsonOut := fs.Bool("json", false, "output JSON summary")
	if err := parseInterleavedFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args()[1:], " "))
	}
	dst := strings.TrimSpace(*outPath)
	if dst == "" {
		dst = strings.TrimSpace(*outLong)
	}
	if dst == "" && fs.NArg() > 0 {
		dst = strings.TrimSpace(fs.Arg(0))
	}
	if dst == "" {
		ts := time.Now().UTC().Format("20060102-150405")
		dst = fmt.Sprintf("axon-backup-%s.tar.zst", ts)
		if *encrypt {
			dst += ".enc"
		}
	}

	var pass string
	if *encrypt || *passEnv != "" || *passFile != "" {
		var err error
		pass, err = resolveBackupPassphrase("", *passEnv, *passFile)
		if err != nil {
			return err
		}
		if pass != "" {
			*encrypt = true
		}
	}
	if *encrypt && pass == "" {
		return errors.New("encryption enabled: set AXON_BACKUP_PASSPHRASE or pass --passphrase-env / --passphrase-file")
	}

	report, err := backup.ExportArchive(ctx, backup.ExportOptions{
		DataDir:    *dataDir,
		OutputPath: dst,
		Encrypt:    *encrypt,
		Passphrase: pass,
		Collect: backup.CollectOptions{
			ExcludeImported: *excludeImported,
			ExcludeSecrets:  *excludeSecrets,
		},
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(report)
	}
	encLabel := "plain"
	if report.Encrypted {
		encLabel = "AES-256-GCM encrypted"
	}
	fmt.Printf("Exported Axon backup to %s (%s)\n", report.OutputPath, encLabel)
	fmt.Printf("  Files      : %d (+%d symlinks, %d ephemeral entries skipped)\n", report.FileCount, report.SymlinkCount, report.ExcludedCount)
	fmt.Printf("  Size       : %s -> %s (%.1f%%)\n",
		formatBytes(report.UncompressedBytes),
		formatBytes(report.ArchiveBytes),
		compressionPct(report.ArchiveBytes, report.UncompressedBytes))
	return nil
}

func runBackupImport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup import", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "target Axon data directory")
	passEnv := fs.String("passphrase-env", "", "env var containing backup passphrase")
	passFile := fs.String("passphrase-file", "", "file containing backup passphrase")
	var remapFlags backupMultiFlag
	fs.Var(&remapFlags, "remap-path", "remap host path prefix (old=new); repeatable")
	keepNet := fs.Bool("keep-local-network-config", false, "preserve existing daemon network config (listen_addr/public_url/ssh_host)")
	keepWT := fs.Bool("keep-worktrees", false, "do not clear old managed worktree_path entries in sqlite")
	dryRun := fs.Bool("dry-run", false, "verify archive and preview restore without modifying target")
	force := fs.Bool("force", false, "bypass running-daemon safety check")
	jsonOut := fs.Bool("json", false, "output JSON summary")
	if err := parseInterleavedFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: axon backup import <archive-path> [flags]")
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args()[1:], " "))
	}
	archivePath := fs.Arg(0)

	remaps, err := backup.ParsePathRemaps(remapFlags)
	if err != nil {
		return err
	}
	pass, err := resolveBackupPassphrase("", *passEnv, *passFile)
	if err != nil {
		return err
	}

	report, err := backup.ImportArchive(ctx, archivePath, backup.RestoreOptions{
		TargetDataDir:          *dataDir,
		Passphrase:             pass,
		PathRemaps:             remaps,
		KeepLocalNetworkConfig: *keepNet,
		ClearStaleWorktrees:    !*keepWT,
		DryRun:                 *dryRun,
		Force:                  *force,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(report)
	}
	printRestoreSummary(report)
	return nil
}

func runBackupTarget(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: axon backup target <add|list|test|remove> [args...]")
	}
	switch args[0] {
	case "add", "set":
		return runBackupTargetAdd(args[1:])
	case "list", "ls":
		return runBackupTargetList(args[1:])
	case "test":
		return runBackupTargetTest(ctx, args[1:])
	case "remove", "rm", "delete":
		return runBackupTargetRemove(args[1:])
	default:
		return fmt.Errorf("unknown target subcommand %q (expected: add | list | test | remove)", args[0])
	}
}

func runBackupTargetAdd(args []string) error {
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: axon backup target add <name> --type <local|s3|exec> [flags]")
	}
	name := args[0]
	fs := flag.NewFlagSet("backup target add", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	driverType := fs.String("type", "", "storage driver type (local | s3 | gcs | webdav | rclone | exec)")
	preset := fs.String("preset", "", "S3 provider preset (qiniu | gcs-s3 | s3 | oss | cos | r2 | tos | minio)")
	prefix := fs.String("prefix", "", "optional key prefix inside storage target")
	pathFlag := fs.String("path", "", "directory path (for --type local)")
	endpoint := fs.String("endpoint", "", "S3 / GCS / WebDAV endpoint URL")
	region := fs.String("region", "", "S3 region")
	bucket := fs.String("bucket", "", "S3 / GCS bucket name")
	pathStyle := fs.Bool("path-style", false, "force S3 path-style addressing")
	virtualHost := fs.Bool("virtual-host", false, "force S3 virtual-hosted-style addressing")
	ak := fs.String("access-key", "", "S3 access key (prefer --access-key-env)")
	akEnv := fs.String("access-key-env", "", "env var holding S3 access key")
	sk := fs.String("secret-key", "", "S3 secret key (prefer --secret-key-env)")
	skEnv := fs.String("secret-key-env", "", "env var holding S3 secret key")
	saFile := fs.String("service-account-file", "", "GCS Service Account JSON file path (for --type gcs)")
	saEnv := fs.String("service-account-env", "", "env var holding GCS Service Account JSON (for --type gcs)")
	tokEnv := fs.String("access-token-env", "", "env var holding GCS bearer access token (for --type gcs)")
	username := fs.String("username", "", "WebDAV username (for --type webdav)")
	password := fs.String("password", "", "WebDAV password (prefer --password-env)")
	passwordEnv := fs.String("password-env", "", "env var holding WebDAV password")
	remote := fs.String("remote", "", "rclone remote specification e.g. gdrive:axon-backup (for --type rclone)")
	rcloneBin := fs.String("rclone-bin", "", "optional path to rclone binary (default: rclone)")
	command := fs.String("command", "", "external adapter executable (for --type exec)")
	var cmdArgs backupMultiFlag
	fs.Var(&cmdArgs, "arg", "extra argument for exec command (repeatable)")
	encrypt := fs.Bool("encrypt", false, "enable client-side AES-256-GCM encryption")
	allowUnencrypted := fs.Bool("allow-unencrypted", false, "explicitly allow unencrypted cloud backups")
	passEnv := fs.String("passphrase-env", "", "env var holding backup encryption passphrase")
	passFile := fs.String("passphrase-file", "", "file path holding backup encryption passphrase")
	overwrite := fs.Bool("overwrite", false, "overwrite existing target with the same name")
	if err := parseInterleavedFlags(fs, args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args(), " "))
	}

	typ := strings.ToLower(strings.TrimSpace(*driverType))
	if typ == "" && *preset != "" {
		typ = "s3"
	}
	if typ == "" {
		return errors.New("--type is required (local | s3 | exec)")
	}

	// Default to client-side encryption for remote/cloud targets (full backup includes secrets).
	encrypted := *encrypt || *passEnv != "" || *passFile != ""
	if typ != "local" && !*allowUnencrypted {
		encrypted = true
	}
	if *allowUnencrypted {
		encrypted = false
	}

	cfg := backup.TargetConfig{
		Name:                  name,
		Type:                  typ,
		Preset:                strings.TrimSpace(*preset),
		Prefix:                strings.TrimSpace(*prefix),
		Path:                  strings.TrimSpace(*pathFlag),
		Endpoint:              strings.TrimSpace(*endpoint),
		Region:                strings.TrimSpace(*region),
		Bucket:                strings.TrimSpace(*bucket),
		AccessKey:             strings.TrimSpace(*ak),
		AccessKeyEnv:          strings.TrimSpace(*akEnv),
		SecretKey:             strings.TrimSpace(*sk),
		SecretKeyEnv:          strings.TrimSpace(*skEnv),
		ServiceAccountFile:    strings.TrimSpace(*saFile),
		ServiceAccountJSONEnv: strings.TrimSpace(*saEnv),
		AccessTokenEnv:        strings.TrimSpace(*tokEnv),
		Username:              strings.TrimSpace(*username),
		Password:              strings.TrimSpace(*password),
		PasswordEnv:           strings.TrimSpace(*passwordEnv),
		Remote:                strings.TrimSpace(*remote),
		RcloneBin:             strings.TrimSpace(*rcloneBin),
		Command:               strings.TrimSpace(*command),
		Args:                  cmdArgs,
		Encrypted:             encrypted,
		PassphraseEnv:         strings.TrimSpace(*passEnv),
		PassphraseFile:        strings.TrimSpace(*passFile),
	}
	if *pathStyle {
		v := true
		cfg.PathStyle = &v
	} else if *virtualHost {
		v := false
		cfg.PathStyle = &v
	}

	if err := backup.SaveTarget(*dataDir, cfg, *overwrite); err != nil {
		return err
	}
	fmt.Printf("Saved backup target %q (type=%s, encrypted=%v)\n", cfg.Name, cfg.Type, cfg.Encrypted)
	if cfg.Encrypted && cfg.PassphraseEnv == "" && cfg.PassphraseFile == "" {
		fmt.Println("  Tip: set AXON_BACKUP_PASSPHRASE (or reconfigure with --passphrase-env / --passphrase-file) before pushing.")
	}
	return nil
}

func runBackupTargetList(args []string) error {
	fs := flag.NewFlagSet("backup target list", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	targets, err := backup.LoadTargets(*dataDir)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(targets))
	for k := range targets {
		names = append(names, k)
	}
	sort.Strings(names)

	redacted := make([]backup.TargetConfig, 0, len(names))
	for _, n := range names {
		redacted = append(redacted, targets[n].RedactedCopy())
	}
	if *jsonOut {
		return printJSON(redacted)
	}
	if len(redacted) == 0 {
		fmt.Println("No backup targets configured. Add one with: axon backup target add <name> --type <local|s3|exec> ...")
		return nil
	}
	fmt.Printf("%-16s %-8s %-8s %-10s %s\n", "NAME", "TYPE", "PRESET", "ENCRYPTED", "LOCATION")
	for _, t := range redacted {
		loc := t.Path
		switch t.Type {
		case "s3":
			loc = fmt.Sprintf("s3://%s/%s (%s)", t.Bucket, t.Prefix, t.Endpoint)
		case "gcs":
			loc = fmt.Sprintf("gs://%s/%s", t.Bucket, t.Prefix)
		case "webdav":
			loc = fmt.Sprintf("%s/%s", strings.TrimRight(t.Endpoint, "/"), t.Prefix)
		case "rclone":
			loc = t.Remote
		case "exec":
			loc = t.Command
		}
		fmt.Printf("%-16s %-8s %-8s %-10v %s\n", t.Name, t.Type, t.Preset, t.Encrypted, loc)
	}
	return nil
}

func runBackupTargetTest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup target test", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	if err := parseInterleavedFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: axon backup target test <name>")
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args()[1:], " "))
	}
	name := fs.Arg(0)
	cfg, err := backup.GetTarget(*dataDir, name)
	if err != nil {
		return err
	}
	st, err := backup.OpenStore(cfg)
	if err != nil {
		return err
	}
	if err := backup.TestStore(ctx, st); err != nil {
		return fmt.Errorf("target %q connectivity test failed: %w", name, err)
	}
	fmt.Printf("Target %q (%s) connectivity OK (put/stat/get/list/delete verified)\n", name, cfg.Type)
	return nil
}

func runBackupTargetRemove(args []string) error {
	fs := flag.NewFlagSet("backup target remove", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	if err := parseInterleavedFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: axon backup target remove <name>")
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(fs.Args()[1:], " "))
	}
	name := fs.Arg(0)
	if err := backup.RemoveTarget(*dataDir, name); err != nil {
		return err
	}
	fmt.Printf("Removed backup target %q\n", name)
	return nil
}

func openTargetForCLI(dataDir, targetName, passEnv, passFile string) (backup.TargetConfig, backup.BlobStore, string, error) {
	if strings.TrimSpace(targetName) == "" {
		return backup.TargetConfig{}, nil, "", errors.New("--target is required")
	}
	cfg, err := backup.GetTarget(dataDir, targetName)
	if err != nil {
		return backup.TargetConfig{}, nil, "", err
	}
	st, err := backup.OpenStore(cfg)
	if err != nil {
		return backup.TargetConfig{}, nil, "", err
	}
	var override string
	if passEnv != "" || passFile != "" {
		override, err = resolveBackupPassphrase("", passEnv, passFile)
		if err != nil {
			return backup.TargetConfig{}, nil, "", err
		}
	}
	pass, err := cfg.ResolvePassphrase(override)
	if err != nil {
		return backup.TargetConfig{}, nil, "", err
	}
	return cfg, st, pass, nil
}

func runBackupPush(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup push", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	targetName := fs.String("target", "", "configured backup target name")
	passEnv := fs.String("passphrase-env", "", "override passphrase env var")
	passFile := fs.String("passphrase-file", "", "override passphrase file")
	concurrency := fs.Int("concurrency", 4, "parallel chunk upload workers")
	excludeImported := fs.Bool("exclude-imported", false, "exclude imported/ external CLI history")
	excludeSecrets := fs.Bool("exclude-secrets", false, "exclude API keys & tokens")
	jsonOut := fs.Bool("json", false, "output JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, pass, err := openTargetForCLI(*dataDir, *targetName, *passEnv, *passFile)
	if err != nil {
		return err
	}
	if cfg.Encrypted && pass == "" {
		return fmt.Errorf("target %q requires encryption passphrase (set AXON_BACKUP_PASSPHRASE or configure --passphrase-env / --passphrase-file)", cfg.Name)
	}

	report, err := backup.PushSnapshot(ctx, st, backup.PushOptions{
		DataDir:     *dataDir,
		TargetName:  cfg.Name,
		Encrypt:     cfg.Encrypted,
		Passphrase:  pass,
		Concurrency: *concurrency,
		Collect: backup.CollectOptions{
			ExcludeImported: *excludeImported,
			ExcludeSecrets:  *excludeSecrets,
		},
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(report)
	}
	fmt.Printf("Pushed snapshot %s to target %q (encrypted=%v, %.1fs)\n",
		report.SnapshotID, cfg.Name, report.Encrypted, report.DurationSeconds)
	fmt.Printf("  Files      : %d (+%d symlinks, %d cache hits, %d ephemeral skipped)\n",
		report.FileCount, report.SymlinkCount, report.CacheHitFiles, report.ExcludedCount)
	fmt.Printf("  Chunks     : %d uploaded, %d reused (total %d)\n",
		report.ChunksUploaded, report.ChunksReused, report.ChunksTotal)
	fmt.Printf("  Transfer   : %s uploaded (logical %s)\n",
		formatBytes(report.BytesUploaded), formatBytes(report.TotalBytes))
	return nil
}

func runBackupSnapshots(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup snapshots", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	targetName := fs.String("target", "", "configured backup target name")
	passEnv := fs.String("passphrase-env", "", "override passphrase env var")
	passFile := fs.String("passphrase-file", "", "override passphrase file")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, pass, err := openTargetForCLI(*dataDir, *targetName, *passEnv, *passFile)
	if err != nil {
		return err
	}
	snaps, err := backup.ListSnapshotsChecked(ctx, st, pass, cfg.Encrypted)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(snaps)
	}
	if len(snaps) == 0 {
		fmt.Println("No snapshots found in target.")
		return nil
	}
	fmt.Printf("%-26s %-20s %-18s %-8s %s\n", "SNAPSHOT ID", "CREATED (UTC)", "HOST", "FILES", "SIZE")
	for _, s := range snaps {
		fmt.Printf("%-26s %-20s %-18s %-8d %s\n",
			s.ID, s.CreatedAt.UTC().Format("2006-01-02 15:04:05"), s.Hostname, s.FileCount, formatBytes(s.TotalBytes))
	}
	return nil
}

func runBackupRestore(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup restore", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "target Axon data directory")
	targetName := fs.String("target", "", "configured backup target name")
	snapshotRef := fs.String("snapshot", "latest", "snapshot ID, unique prefix, or 'latest'")
	passEnv := fs.String("passphrase-env", "", "override passphrase env var")
	passFile := fs.String("passphrase-file", "", "override passphrase file")
	var remapFlags backupMultiFlag
	fs.Var(&remapFlags, "remap-path", "remap host path prefix (old=new); repeatable")
	keepNet := fs.Bool("keep-local-network-config", false, "preserve existing daemon network config")
	keepWT := fs.Bool("keep-worktrees", false, "do not clear old managed worktree_path entries in sqlite")
	dryRun := fs.Bool("dry-run", false, "preview restore without modifying target")
	force := fs.Bool("force", false, "bypass running-daemon safety check")
	jsonOut := fs.Bool("json", false, "output JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, pass, err := openTargetForCLI(*dataDir, *targetName, *passEnv, *passFile)
	if err != nil {
		return err
	}
	remaps, err := backup.ParsePathRemaps(remapFlags)
	if err != nil {
		return err
	}
	report, err := backup.RestoreSnapshot(ctx, st, *snapshotRef, backup.RestoreOptions{
		TargetDataDir:          *dataDir,
		Passphrase:             pass,
		RequireEncrypted:       cfg.Encrypted,
		PathRemaps:             remaps,
		KeepLocalNetworkConfig: *keepNet,
		ClearStaleWorktrees:    !*keepWT,
		DryRun:                 *dryRun,
		Force:                  *force,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(report)
	}
	printRestoreSummary(report)
	return nil
}

func runBackupVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup verify", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	targetName := fs.String("target", "", "configured backup target name")
	passEnv := fs.String("passphrase-env", "", "override passphrase env var")
	passFile := fs.String("passphrase-file", "", "override passphrase file")
	readData := fs.Bool("read-data", false, "download, decrypt, and SHA-256 verify every chunk payload")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, pass, err := openTargetForCLI(*dataDir, *targetName, *passEnv, *passFile)
	if err != nil {
		return err
	}
	report, err := backup.VerifyRepoChecked(ctx, st, pass, *readData, cfg.Encrypted)
	if err != nil {
		return err
	}
	if *jsonOut {
		if err := printJSON(report); err != nil {
			return err
		}
		if !report.OK {
			return errors.New("backup verification failed")
		}
		return nil
	}
	status := "OK"
	if !report.OK {
		status = "FAILED"
	}
	fmt.Printf("Backup verify: %s (snapshots=%d, referenced_chunks=%d, present=%d, data_verified=%d)\n",
		status, report.SnapshotsChecked, report.ChunksReferenced, report.ChunksPresent, report.ChunksVerified)
	if len(report.MissingChunks) > 0 {
		fmt.Printf("  Missing chunks: %d\n", len(report.MissingChunks))
	}
	if len(report.CorruptChunks) > 0 {
		fmt.Printf("  Corrupt chunks: %d\n", len(report.CorruptChunks))
	}
	if !report.OK {
		return errors.New("backup verification detected missing or corrupt chunks")
	}
	return nil
}

func runBackupPrune(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup prune", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
	targetName := fs.String("target", "", "configured backup target name")
	passEnv := fs.String("passphrase-env", "", "override passphrase env var")
	passFile := fs.String("passphrase-file", "", "override passphrase file")
	keepLast := fs.Int("keep-last", 10, "number of most recent snapshots to keep")
	keepDaily := fs.Int("keep-daily", 7, "number of daily snapshots to keep")
	keepWeekly := fs.Int("keep-weekly", 4, "number of weekly snapshots to keep")
	dryRun := fs.Bool("dry-run", false, "preview deletions without modifying remote storage")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, pass, err := openTargetForCLI(*dataDir, *targetName, *passEnv, *passFile)
	if err != nil {
		return err
	}
	report, err := backup.PruneRepo(ctx, st, pass, backup.PrunePolicy{
		KeepLast:         *keepLast,
		KeepDaily:        *keepDaily,
		KeepWeekly:       *keepWeekly,
		DryRun:           *dryRun,
		RequireEncrypted: cfg.Encrypted,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(report)
	}
	prefix := "Pruned"
	if report.DryRun {
		prefix = "[dry-run] Would prune"
	}
	fmt.Printf("%s %d snapshots (kept %d), %d orphan chunks (%s reclaimed)\n",
		prefix, len(report.DeletedSnapshots), len(report.KeptSnapshots), report.DeletedChunks, formatBytes(report.ReclaimedBytes))
	return nil
}

func runBackupSchedule(args []string) error {
	sub := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "show", "get", "status":
		fs := flag.NewFlagSet("backup schedule show", flag.ContinueOnError)
		dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
		jsonOut := fs.Bool("json", false, "output JSON")
		if err := parseInterleavedFlags(fs, rest); err != nil {
			return err
		}
		svc := backup.NewService(*dataDir)
		sched := svc.GetSchedule()
		if *jsonOut {
			return printJSON(sched)
		}
		fmt.Printf("Scheduled Backup: enabled=%v, cadence=%s (%02d:%02d), auto_prune=%v (keep last=%d daily=%d weekly=%d)\n",
			sched.Enabled, sched.Cadence, sched.Hour, sched.Minute, sched.AutoPrune, sched.KeepLast, sched.KeepDaily, sched.KeepWeekly)
		if next := sched.NextRunAfter(time.Now()); next != nil {
			fmt.Printf("Next Run (local): %s\n", next.Local().Format("2006-01-02 15:04:05"))
		}
		return nil

	case "set":
		fs := flag.NewFlagSet("backup schedule set", flag.ContinueOnError)
		dataDir := fs.String("data-dir", defaultBackupDataDir(), "Axon data directory")
		enable := fs.Bool("enable", false, "enable scheduled automatic backups")
		disable := fs.Bool("disable", false, "disable scheduled automatic backups")
		cadence := fs.String("cadence", "", "hourly | every_6h | every_12h | daily | weekly")
		hour := fs.Int("hour", -1, "hour of day 0..23 (for daily/weekly)")
		minute := fs.Int("minute", -1, "minute 0..59")
		weekday := fs.Int("weekday", -1, "weekday 0=Sun..6=Sat (for weekly)")
		targetsCSV := fs.String("targets", "", "comma-separated target names (empty = all targets)")
		autoPrune := fs.String("auto-prune", "", "true | false")
		keepLast := fs.Int("keep-last", -1, "retention keep-last")
		keepDaily := fs.Int("keep-daily", -1, "retention keep-daily")
		keepWeekly := fs.Int("keep-weekly", -1, "retention keep-weekly")
		if err := parseInterleavedFlags(fs, rest); err != nil {
			return err
		}
		svc := backup.NewService(*dataDir)
		p := svc.GetSchedule()
		if *enable {
			p.Enabled = true
		}
		if *disable {
			p.Enabled = false
		}
		if strings.TrimSpace(*cadence) != "" {
			p.Cadence = *cadence
		}
		if *hour >= 0 {
			p.Hour = *hour
		}
		if *minute >= 0 {
			p.Minute = *minute
		}
		if *weekday >= 0 {
			p.Weekday = *weekday
		}
		targetsSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "targets" {
				targetsSet = true
			}
		})
		if targetsSet {
			var list []string
			for _, part := range strings.Split(*targetsCSV, ",") {
				if t := strings.TrimSpace(part); t != "" {
					list = append(list, t)
				}
			}
			p.Targets = list
		}
		if strings.EqualFold(*autoPrune, "true") {
			p.AutoPrune = true
		} else if strings.EqualFold(*autoPrune, "false") {
			p.AutoPrune = false
		}
		if *keepLast >= 0 {
			p.KeepLast = *keepLast
		}
		if *keepDaily >= 0 {
			p.KeepDaily = *keepDaily
		}
		if *keepWeekly >= 0 {
			p.KeepWeekly = *keepWeekly
		}
		saved, err := svc.SaveSchedule(p)
		if err != nil {
			return err
		}
		fmt.Printf("Saved backup schedule: enabled=%v cadence=%s (%02d:%02d) auto_prune=%v\n",
			saved.Enabled, saved.Cadence, saved.Hour, saved.Minute, saved.AutoPrune)
		return nil

	default:
		return fmt.Errorf("unknown schedule subcommand %q (expected: show | set)", sub)
	}
}

func runBackupApplyRestore(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup _apply-restore", flag.ContinueOnError)
	specPath := fs.String("spec", "", "path to restore cutover spec JSON")
	if err := parseInterleavedFlags(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*specPath) == "" {
		return errors.New("--spec is required")
	}
	defer func() {
		_ = os.Remove(*specPath)
	}()
	spec, err := backup.ReadRestoreCutoverSpec(*specPath)
	if err != nil {
		return err
	}
	logger := log.New(os.Stderr, "[axon-restore] ", log.LstdFlags)
	return backup.ApplyStagedRestoreCutover(ctx, spec, logger)
}

func printRestoreSummary(r *backup.RestoreReport) {
	verb := "Restored"
	if r.DryRun {
		verb = "[dry-run] Verified"
	}
	fmt.Printf("%s Axon backup into %s (from host=%s)\n", verb, r.TargetDataDir, r.SourceHostname)
	fmt.Printf("  Files      : %d (+%d symlinks, %s)\n", r.FilesRestored, r.SymlinksRestored, formatBytes(r.BytesRestored))
	if r.RemappedDBRows > 0 {
		fmt.Printf("  Path remap : %d SQLite rows updated\n", r.RemappedDBRows)
	}
	if r.ClearedWorktrees > 0 {
		fmt.Printf("  Worktrees  : %d stale worktree paths cleared\n", r.ClearedWorktrees)
	}
	if r.ResetRunningSessions > 0 {
		fmt.Printf("  Sessions   : %d mid-turn sessions reset to idle\n", r.ResetRunningSessions)
	}
	if r.PreviousBackupDir != "" {
		fmt.Printf("  Rollback   : previous data dir preserved at %s\n", r.PreviousBackupDir)
	}
	for _, w := range r.Warnings {
		fmt.Printf("  Warning    : %s\n", w)
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func compressionPct(compressed, raw int64) float64 {
	if raw <= 0 {
		return 100
	}
	return float64(compressed) * 100 / float64(raw)
}
