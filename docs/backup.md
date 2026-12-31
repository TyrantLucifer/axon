# Axon Backup & Host Migration Guide

Axon provides a decoupled, three-layer backup and full primary migration system (`axon backup`):

1. **Asset Collector & Restorer** — Full primary state by default (`axon.db` via online SQLite `VACUUM INTO` hot snapshot, `vault/`, `sessions/`, `imported/` for zero-resync NodeMesh continuity, `agents/`, `skills/`, `commands/`, `plugins/`, `router/ROUTER.md`, `config.json`, `providers*`, `feishu_*`, etc.), automatically excluding ephemeral host data (`worktrees/`, `upgrades/`, `router/scratch/`, `*.lock`, `*.log`, sockets, WAL/SHM).
2. **Snapshot & Incremental Engine** — Single-file `.axon-backup.tar.zst[.enc]` offline migration bundles + Content-Addressed Storage (CAS) incremental chunked snapshots with client-side `AES-256-GCM` encryption (`PBKDF2-HMAC-SHA256`).
3. **Pluggable `BlobStore` SPI** — Minimal 5-operation storage interface (`Put / Get / Stat / List / Delete`) supporting:
   - `local` (local disk / NAS / NFS / removable drive)
   - `s3` (pure-Go SigV4 client with presets for `qiniu`, `gcs-s3`, `s3`, `oss`, `cos`, `r2`, `tos`, `minio`)
   - `exec` (generic external command adapter for `rclone` or any custom storage backend)

---

## 1. Full Primary Host Migration (Offline Single File)

```bash
# On the old primary host (can run live while axond is serving; uses SQLite VACUUM INTO)
axon backup export -o axon-migrate.tar.zst

# Or encrypted with client-side AES-256-GCM
export AXON_BACKUP_PASSPHRASE='your-strong-passphrase'
axon backup export -o axon-migrate.tar.zst.enc --encrypt

# Copy to the new host, preview with --dry-run, then restore with path remapping
axon backup import axon-migrate.tar.zst.enc \
  --remap-path /home/olduser=/home/newuser \
  --keep-local-network-config \
  --dry-run

axon backup import axon-migrate.tar.zst.enc \
  --remap-path /home/olduser=/home/newuser \
  --keep-local-network-config
```

- Existing `~/.axon` on the destination host is automatically moved to `~/.axon.pre-restore-<timestamp>` for instant rollback.
- Remote `axon node` machines keep their `node_tokens` and `imported/` manifest byte sizes intact—just point them at the new primary URL and they reconnect without re-pairing or re-uploading historical sessions.

---

## 2. Incremental Cloud / Local Backups (CAS Deduplication)

### Qiniu Kodo (S3-Compatible)
```bash
export QINIU_AK='...'
export QINIU_SK='...'
export AXON_BACKUP_PASSPHRASE='your-strong-passphrase'

axon backup target add qiniu --type s3 --preset qiniu \
  --region cn-east-1 --bucket my-axon-backup --prefix primary \
  --access-key-env QINIU_AK --secret-key-env QINIU_SK \
  --passphrase-env AXON_BACKUP_PASSPHRASE

axon backup target test qiniu
axon backup push --target qiniu
```

### Google Cloud Storage (S3 Interoperability HMAC)
```bash
export GCS_HMAC_KEY='...'
export GCS_HMAC_SECRET='...'
export AXON_BACKUP_PASSPHRASE='your-strong-passphrase'

axon backup target add gcs --type s3 --preset gcs-s3 \
  --bucket my-axon-gcs-bucket --prefix primary \
  --access-key-env GCS_HMAC_KEY --secret-key-env GCS_HMAC_SECRET \
  --passphrase-env AXON_BACKUP_PASSPHRASE

axon backup target test gcs
axon backup push --target gcs
```

### Restore, Verify & Prune
```bash
axon backup snapshots --target qiniu
axon backup verify --target qiniu --read-data
axon backup restore --target qiniu --snapshot latest --remap-path /home/old=/home/new
axon backup prune --target qiniu --keep-last 10 --keep-daily 7 --keep-weekly 4
```

### Custom Storage via `exec` Adapter (`rclone`, private storage, etc.)
Configure `--type exec --command /path/to/adapter.sh` implementing 5 subcommands:
- `put <key>` (reads stdin)
- `get <key>` (writes stdout; exit `44` for not found)
- `stat <key>` (writes JSON `{"key":"...","size":123}`; exit `44` for not found)
- `list <prefix>` (writes JSON array or NDJSON of `{"key":"...","size":123}`)
- `delete <key>` (idempotent)
