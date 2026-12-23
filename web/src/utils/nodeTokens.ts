import type { NodeToken } from "../types";

/**
 * Returns true when a token value is empty or looks like a server-masked / hashed
 * fingerprint (e.g. "sha256:29a7...af8a", "axn_ab...cd12", "****") rather than a
 * usable plaintext node join secret.
 */
export function isMaskedNodeToken(raw: string | null | undefined): boolean {
  const trimmed = (raw ?? "").trim();
  if (!trimmed) return true;
  if (trimmed.toLowerCase().startsWith("sha256:")) return true;
  if (trimmed.includes("...") || trimmed.includes("****") || trimmed.includes("••••")) {
    return true;
  }
  return false;
}

/**
 * Resolves the plaintext join secret for a listed token when available in the
 * current page session (just created), or null when only the masked hash exists.
 */
export function resolveCopyableNodeToken(
  tok: Pick<NodeToken, "id" | "token">,
  sessionPlaintextById: Record<string, string>
): string | null {
  const revealed = sessionPlaintextById[tok.id];
  if (revealed && !isMaskedNodeToken(revealed)) {
    return revealed.trim();
  }
  if (!isMaskedNodeToken(tok.token)) {
    return tok.token.trim();
  }
  return null;
}

/**
 * Formats a token for compact display in the token list without double-masking
 * fingerprints already redacted by the server (e.g. "sha256:29a7...af8a").
 */
export function formatNodeTokenPreview(raw: string | null | undefined): string {
  const trimmed = (raw ?? "").trim();
  if (!trimmed) return "";
  if (isMaskedNodeToken(trimmed)) {
    return trimmed;
  }
  if (trimmed.length <= 14) {
    return "••••";
  }
  return `${trimmed.slice(0, 10)}••••${trimmed.slice(-4)}`;
}

function escapeDoubleQuotedShellArg(raw: string): string {
  return raw.replace(/[\\"$`]/g, (ch) => `\\${ch}`);
}

export interface NodeJoinCommandOptions {
  serverOrigin: string;
  token: string;
  name: string;
  daemon: boolean;
  autoAdopt: boolean;
}

/**
 * Builds the copyable `axon node join` CLI command for a plaintext node token.
 */
export function buildNodeJoinCommand(opts: NodeJoinCommandOptions): string {
  const safeName = escapeDoubleQuotedShellArg(opts.name);
  return `axon node join${opts.daemon ? " -d" : ""} --server ${opts.serverOrigin} --token ${opts.token} --name "${safeName}"${opts.autoAdopt ? " --auto-adopt" : ""}`;
}
