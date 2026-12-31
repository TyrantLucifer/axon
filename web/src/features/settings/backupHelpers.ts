import type { BackupTargetConfig } from "../../types";

export interface BackupDriverTemplate {
  id: string;
  label: string;
  subtitle: string;
  type: BackupTargetConfig["type"];
  preset?: string;
  defaultRegion?: string;
  defaultEndpoint?: string;
  pathStyle?: boolean;
  defaultEncrypted: boolean;
}

export const BACKUP_DRIVER_TEMPLATES: BackupDriverTemplate[] = [
  {
    id: "qiniu",
    label: "七牛云 Kodo",
    subtitle: "S3 兼容协议",
    type: "s3",
    preset: "qiniu",
    defaultRegion: "cn-east-1",
    defaultEndpoint: "https://s3.cn-east-1.qiniucs.com",
    pathStyle: false,
    defaultEncrypted: true,
  },
  {
    id: "gcs",
    label: "Google Cloud",
    subtitle: "原生 Service Account",
    type: "gcs",
    defaultEndpoint: "https://storage.googleapis.com",
    defaultEncrypted: true,
  },
  {
    id: "gcs-s3",
    label: "Google Cloud (S3)",
    subtitle: "HMAC S3 兼容",
    type: "s3",
    preset: "gcs-s3",
    defaultRegion: "auto",
    defaultEndpoint: "https://storage.googleapis.com",
    pathStyle: true,
    defaultEncrypted: true,
  },
  {
    id: "oss",
    label: "阿里云 OSS",
    subtitle: "S3 兼容协议",
    type: "s3",
    preset: "oss",
    defaultRegion: "oss-cn-hangzhou",
    defaultEndpoint: "https://oss-cn-hangzhou.aliyuncs.com",
    pathStyle: false,
    defaultEncrypted: true,
  },
  {
    id: "cos",
    label: "腾讯云 COS",
    subtitle: "S3 兼容协议",
    type: "s3",
    preset: "cos",
    defaultRegion: "ap-shanghai",
    defaultEndpoint: "https://cos.ap-shanghai.myqcloud.com",
    pathStyle: false,
    defaultEncrypted: true,
  },
  {
    id: "r2",
    label: "Cloudflare R2",
    subtitle: "S3 零出口流量费",
    type: "s3",
    preset: "r2",
    defaultRegion: "auto",
    pathStyle: true,
    defaultEncrypted: true,
  },
  {
    id: "s3",
    label: "AWS S3 / MinIO",
    subtitle: "通用 S3 协议",
    type: "s3",
    preset: "minio",
    defaultRegion: "us-east-1",
    pathStyle: true,
    defaultEncrypted: true,
  },
  {
    id: "webdav",
    label: "WebDAV / NAS",
    subtitle: "群晖 / Nextcloud / Alist",
    type: "webdav",
    defaultEncrypted: true,
  },
  {
    id: "rclone",
    label: "rclone 万能后端",
    subtitle: "GDrive / OneDrive / SFTP",
    type: "rclone",
    defaultEncrypted: true,
  },
  {
    id: "local",
    label: "本地目录 / 挂载盘",
    subtitle: "本机 / NFS / 移动硬盘",
    type: "local",
    defaultEncrypted: false,
  },
  {
    id: "exec",
    label: "自定义插件 (Exec)",
    subtitle: "任意私有存储脚本",
    type: "exec",
    defaultEncrypted: true,
  },
];

export function formatBackupBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let v = bytes;
  let idx = 0;
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024;
    idx++;
  }
  return idx === 0 ? `${Math.round(v)} B` : `${v.toFixed(1)} ${units[idx]}`;
}

export function formatBackupDateTime(iso?: string): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function describeTargetLocation(cfg: BackupTargetConfig): string {
  switch (cfg.type) {
    case "s3": {
      const pref = cfg.prefix ? `/${cfg.prefix}` : "";
      return `s3://${cfg.bucket || "<bucket>"}${pref}`;
    }
    case "gcs": {
      const pref = cfg.prefix ? `/${cfg.prefix}` : "";
      return `gs://${cfg.bucket || "<bucket>"}${pref}`;
    }
    case "webdav": {
      const base = (cfg.endpoint || "").replace(/\/+$/, "");
      return cfg.prefix ? `${base}/${cfg.prefix}` : base;
    }
    case "rclone":
      return cfg.prefix ? `${cfg.remote}/${cfg.prefix}` : cfg.remote || "";
    case "exec":
      return cfg.command || "";
    default:
      return cfg.prefix ? `${cfg.path}/${cfg.prefix}` : cfg.path || "";
  }
}

export function shellQuoteArg(v: string): string {
  if (/^[a-zA-Z0-9_./:=+-]+$/.test(v)) return v;
  return `'${v.replace(/'/g, `'\\''`)}'`;
}

export function buildImportMigrationCommand(opts: {
  filename: string;
  encrypted: boolean;
  remapOld?: string;
  remapNew?: string;
  keepLocalNetwork?: boolean;
  dryRun?: boolean;
}): string {
  const parts = ["axon", "backup", "import", shellQuoteArg(opts.filename)];
  if (opts.remapOld?.trim() && opts.remapNew?.trim()) {
    parts.push("--remap-path", shellQuoteArg(`${opts.remapOld.trim()}=${opts.remapNew.trim()}`));
  }
  if (opts.keepLocalNetwork) {
    parts.push("--keep-local-network-config");
  }
  if (opts.dryRun) {
    parts.push("--dry-run");
  }
  const cmd = parts.join(" ");
  if (opts.encrypted) {
    return `AXON_BACKUP_PASSPHRASE='<你的主密码>' ${cmd}`;
  }
  return cmd;
}

export function buildSnapshotRestoreCommand(opts: {
  targetName: string;
  snapshotId: string;
  encrypted: boolean;
  remapOld?: string;
  remapNew?: string;
  keepLocalNetwork?: boolean;
}): string {
  const parts = [
    "axon",
    "backup",
    "restore",
    "--target",
    shellQuoteArg(opts.targetName),
    "--snapshot",
    shellQuoteArg(opts.snapshotId || "latest"),
  ];
  if (opts.remapOld?.trim() && opts.remapNew?.trim()) {
    parts.push("--remap-path", shellQuoteArg(`${opts.remapOld.trim()}=${opts.remapNew.trim()}`));
  }
  if (opts.keepLocalNetwork) {
    parts.push("--keep-local-network-config");
  }
  const cmd = parts.join(" ");
  if (opts.encrypted) {
    return `AXON_BACKUP_PASSPHRASE='<你的主密码>' ${cmd}`;
  }
  return cmd;
}

export function buildDraftFromTemplate(tpl: BackupDriverTemplate): BackupTargetConfig {
  return {
    name: tpl.id === "local" ? "local-nas" : tpl.id,
    type: tpl.type,
    preset: tpl.preset,
    prefix: "primary",
    region: tpl.defaultRegion || "",
    endpoint: tpl.defaultEndpoint || "",
    path_style: tpl.pathStyle,
    encrypted: tpl.defaultEncrypted,
    passphrase_env: tpl.defaultEncrypted ? "AXON_BACKUP_PASSPHRASE" : "",
  };
}
