import test from "node:test";
import assert from "node:assert/strict";
import {
  BACKUP_DRIVER_TEMPLATES,
  buildDraftFromTemplate,
  buildImportMigrationCommand,
  buildSnapshotRestoreCommand,
  describeTargetLocation,
  formatBackupBytes,
} from "../src/features/settings/backupHelpers.ts";

test("BACKUP_DRIVER_TEMPLATES exposes decoupled cloud, NAS, rclone, local, and exec backends", () => {
  const ids = new Set(BACKUP_DRIVER_TEMPLATES.map((t) => t.id));
  for (const required of ["qiniu", "gcs", "gcs-s3", "oss", "r2", "webdav", "rclone", "local", "exec"]) {
    assert.ok(ids.has(required), `missing template ${required}`);
  }
  const qiniu = BACKUP_DRIVER_TEMPLATES.find((t) => t.id === "qiniu");
  const draft = buildDraftFromTemplate(qiniu);
  assert.equal(draft.type, "s3");
  assert.equal(draft.preset, "qiniu");
  assert.equal(draft.encrypted, true);

  const local = BACKUP_DRIVER_TEMPLATES.find((t) => t.id === "local");
  assert.equal(buildDraftFromTemplate(local).encrypted, false);
});

test("buildImportMigrationCommand & buildSnapshotRestoreCommand format remap-path and encryption safely", () => {
  const imp = buildImportMigrationCommand({
    filename: "axon-backup-20270101.tar.zst.enc",
    encrypted: true,
    remapOld: "/home/old user",
    remapNew: "/data00/new",
    keepLocalNetwork: true,
    dryRun: true,
  });
  assert.match(imp, /^AXON_BACKUP_PASSPHRASE=/);
  assert.match(imp, /axon backup import axon-backup-20270101\.tar\.zst\.enc/);
  assert.match(imp, /--remap-path '\/home\/old user=\/data00\/new'/);
  assert.match(imp, /--keep-local-network-config/);
  assert.match(imp, /--dry-run/);

  const rest = buildSnapshotRestoreCommand({
    targetName: "qiniu",
    snapshotId: "20270101T000000Z-abcd1234",
    encrypted: false,
    remapOld: "/a",
    remapNew: "/b",
  });
  assert.equal(
    rest,
    "axon backup restore --target qiniu --snapshot 20270101T000000Z-abcd1234 --remap-path /a=/b"
  );
});

test("describeTargetLocation & formatBackupBytes format each storage driver cleanly", () => {
  assert.equal(
    describeTargetLocation({ name: "q", type: "s3", bucket: "bkt", prefix: "p1", encrypted: true }),
    "s3://bkt/p1"
  );
  assert.equal(
    describeTargetLocation({ name: "g", type: "gcs", bucket: "gcs-bkt", prefix: "main", encrypted: true }),
    "gs://gcs-bkt/main"
  );
  assert.equal(
    describeTargetLocation({ name: "r", type: "rclone", remote: "gdrive:axon", encrypted: true }),
    "gdrive:axon"
  );
  assert.equal(formatBackupBytes(0), "0 B");
  assert.equal(formatBackupBytes(1536), "1.5 KiB");
  assert.equal(formatBackupBytes(2 * 1024 * 1024 * 1024), "2.0 GiB");
});
