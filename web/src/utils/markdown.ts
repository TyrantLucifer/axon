/**
 * Pure Markdown normalization utilities and safe allowlisted HTML remark plugin.
 * Zero React/DOM runtime dependencies so it can be unit-tested directly under Node.
 */

export interface MdastNode {
  type: string;
  value?: string;
  children?: MdastNode[];
  data?: {
    hName?: string;
    hProperties?: Record<string, unknown>;
    [key: string]: unknown;
  };
  [key: string]: unknown;
}

interface TextRange {
  start: number;
  end: number;
}

const WHITESPACE_RE = /\s/;
// Unicode Punctuation (P*) and Symbols (S*) — matches CommonMark 0.30+ punctuation definition
// including CJK punctuation (「」『』（）【】《》“”‘’、。，！？：；) and ASCII symbols (` $ + = | etc.).
const PUNCT_OR_SYMBOL_RE = /[\p{P}\p{S}]/u;

const VOID_BR_RE = /^<br\s*\/?>$/i;
const MULTI_BR_RE = /^(?:\s*<br\s*\/?>\s*)+$/i;
const VOID_HR_RE = /^<hr\s*\/?>$/i;

const SAFE_INLINE_TAG_LIST = "kbd|sup|sub|mark|u|s|del|ins|b|strong|i|em|small";
const SAFE_INLINE_OPEN_RE = new RegExp(`^<(${SAFE_INLINE_TAG_LIST})\\s*>$`, "i");
const SAFE_INLINE_CLOSE_RE = new RegExp(`^<\\/(${SAFE_INLINE_TAG_LIST})\\s*>$`, "i");

// Strictly allow <details> or <details open> (no other attributes) with optional inline <summary>...</summary>.
const DETAILS_OPEN_RE =
  /^<details(?:\s+(open)(?:="")?)?\s*>(?:\s*<summary\s*>([\s\S]*?)<\/summary\s*>)?\s*$/i;
const SUMMARY_BLOCK_RE = /^<summary\s*>([\s\S]*?)<\/summary\s*>$/i;
const DETAILS_CLOSE_RE = /^<\/details\s*>$/i;

const SUMMARY_INLINE_TOKEN_RE = new RegExp(
  `(<(?:${SAFE_INLINE_TAG_LIST}|code)\\s*>|<\\/(?:${SAFE_INLINE_TAG_LIST}|code)\\s*>)`,
  "gi"
);
const SUMMARY_OPEN_RE = new RegExp(`^<(${SAFE_INLINE_TAG_LIST}|code)\\s*>$`, "i");
const SUMMARY_CLOSE_RE = new RegExp(`^<\\/(${SAFE_INLINE_TAG_LIST}|code)\\s*>$`, "i");

const BLOCK_CONTAINER_TYPES = new Set([
  "root",
  "blockquote",
  "listItem",
  "safeHtmlDetails",
]);

/**
 * Finds exact CommonMark inline code spans (`...`, ``...``, etc.) in a single-line or multi-line chunk.
 */
function findInlineCodeRanges(text: string): TextRange[] {
  const ranges: TextRange[] = [];
  let i = 0;
  while (i < text.length) {
    if (text[i] !== "`") {
      i++;
      continue;
    }
    let tickLen = 1;
    while (i + tickLen < text.length && text[i + tickLen] === "`") {
      tickLen++;
    }
    let j = i + tickLen;
    let closeIdx = -1;
    while (j < text.length) {
      if (text[j] !== "`") {
        j++;
        continue;
      }
      let run = 1;
      while (j + run < text.length && text[j + run] === "`") {
        run++;
      }
      if (run === tickLen) {
        closeIdx = j;
        break;
      }
      j += run;
    }
    if (closeIdx !== -1) {
      ranges.push({ start: i, end: closeIdx + tickLen });
      i = closeIdx + tickLen;
    } else {
      i += tickLen;
    }
  }
  return ranges;
}

/**
 * Finds simple inline math ($...$ and $$...$$) ranges outside inline code ranges.
 */
function findInlineMathRanges(text: string, codeRanges: TextRange[]): TextRange[] {
  if (!text.includes("$")) return [];
  const ranges: TextRange[] = [];
  const inCode = (pos: number) => codeRanges.some((r) => pos >= r.start && pos < r.end);
  let i = 0;
  while (i < text.length) {
    if (text[i] !== "$" || inCode(i) || (i > 0 && text[i - 1] === "\\")) {
      i++;
      continue;
    }
    const isDouble = text[i + 1] === "$";
    const delimLen = isDouble ? 2 : 1;
    let j = i + delimLen;
    let closeIdx = -1;
    while (j < text.length) {
      if (inCode(j)) {
        j++;
        continue;
      }
      if (text[j] === "$" && text[j - 1] !== "\\") {
        if (isDouble && text[j + 1] === "$") {
          closeIdx = j;
          break;
        }
        if (!isDouble && text[j + 1] !== "$") {
          closeIdx = j;
          break;
        }
      }
      j++;
    }
    if (closeIdx !== -1) {
      ranges.push({ start: i, end: closeIdx + delimLen });
      i = closeIdx + delimLen;
    } else {
      i += delimLen;
    }
  }
  return ranges;
}

function isInsideRanges(pos: number, ranges: TextRange[]): boolean {
  for (const r of ranges) {
    if (pos >= r.start && pos < r.end) return true;
  }
  return false;
}

function prevCodePointChar(s: string, index: number): string {
  if (index <= 0) return "";
  const code = s.charCodeAt(index - 1);
  if (code >= 0xdc00 && code <= 0xdfff && index >= 2) {
    const high = s.charCodeAt(index - 2);
    if (high >= 0xd800 && high <= 0xdbff) {
      return s.slice(index - 2, index);
    }
  }
  return s[index - 1];
}

function nextCodePointChar(s: string, index: number): string {
  if (index >= s.length) return "";
  const cp = s.codePointAt(index);
  if (cp === undefined) return "";
  return String.fromCodePoint(cp);
}

/**
 * Converts LaTeX \(...\) and \[...\] delimiters into $...$ and $$...$$ outside of
 * fenced code blocks and inline code spans so remark-math + rehype-katex render them.
 */
export function normalizeMathDelimiters(input: string): string {
  if (!input.includes("\\(") && !input.includes("\\[")) {
    return input;
  }
  const replaceInlineSegment = (seg: string): string =>
    seg
      .replace(/\\\[([\s\S]*?)\\\]/g, (full, body: string) => {
        const trimmed = body.trim();
        return trimmed ? `\n$$\n${trimmed}\n$$\n` : full;
      })
      .replace(/\\\(([^\n]*?)\\\)/g, (full, body: string) => {
        const trimmed = body.trim();
        return trimmed ? `$${trimmed}$` : full;
      });

  const rewriteChunk = (chunk: string): string => {
    const codeRanges = findInlineCodeRanges(chunk);
    if (codeRanges.length === 0) {
      return replaceInlineSegment(chunk);
    }
    let out = "";
    let cursor = 0;
    for (const r of codeRanges) {
      if (r.start > cursor) {
        out += replaceInlineSegment(chunk.slice(cursor, r.start));
      }
      out += chunk.slice(r.start, r.end);
      cursor = r.end;
    }
    if (cursor < chunk.length) {
      out += replaceInlineSegment(chunk.slice(cursor));
    }
    return out;
  };

  return mapOutsideFences(input, (normalLines) => rewriteChunk(normalLines.join("\n")));
}

/**
 * Fixes CommonMark §6.2 flanking delimiter failures when `**...**` or `~~...~~` wraps
 * punctuation/symbols (such as CJK quotes/brackets 「」（）“” or inline code `foo`)
 * directly adjacent to CJK or word characters without spaces.
 *
 * Example: `测试**「加粗」**后面` -> `测试 **「加粗」** 后面`
 * Only modifies matched pairs on a line outside fenced code blocks, inline code, and math.
 */
export function normalizeCJKEmphasisFlankingLine(line: string): string {
  let out = line;
  if (out.includes("**")) {
    out = fixDelimFlankingOnLine(out, "*");
  }
  if (out.includes("~~")) {
    out = fixDelimFlankingOnLine(out, "~");
  }
  return out;
}

function fixDelimFlankingOnLine(line: string, ch: "*" | "~"): string {
  const codeRanges = findInlineCodeRanges(line);
  const mathRanges = findInlineMathRanges(line, codeRanges);
  const skipRanges = mathRanges.length > 0 ? [...codeRanges, ...mathRanges] : codeRanges;

  // Collect candidate exact 2-char delimiter positions outside code/math.
  const positions: number[] = [];
  for (let i = 0; i < line.length - 1; ) {
    if (isInsideRanges(i, skipRanges)) {
      i++;
      continue;
    }
    if (line[i] === "\\" && i + 1 < line.length) {
      i += 2;
      continue;
    }
    if (line[i] === ch && line[i + 1] === ch) {
      // Skip runs of 3+ chars (e.g., ***, ****, ~~~)
      const prevSame = i > 0 && line[i - 1] === ch;
      const nextSame = i + 2 < line.length && line[i + 2] === ch;
      if (prevSame || nextSame) {
        let end = i + 2;
        while (end < line.length && line[end] === ch) end++;
        i = end;
        continue;
      }
      const prev = prevCodePointChar(line, i);
      const next = nextCodePointChar(line, i + 2);
      // Skip standalone delimiter surrounded by whitespace on both sides (e.g. `a ** b`)
      const prevWS = !prev || WHITESPACE_RE.test(prev);
      const nextWS = !next || WHITESPACE_RE.test(next);
      if (!(prevWS && nextWS)) {
        positions.push(i);
      }
      i += 2;
      continue;
    }
    i++;
  }

  if (positions.length < 2) {
    return line;
  }

  // Pair opening and closing delimiters strictly while respecting CommonMark whitespace rules:
  // an opener cannot be followed by whitespace; a closer cannot be preceded by whitespace.
  const pairs: Array<[number, number]> = [];
  let openPos = -1;
  for (const pos of positions) {
    const prev = prevCodePointChar(line, pos);
    const next = nextCodePointChar(line, pos + 2);
    const canOpen = Boolean(next) && !WHITESPACE_RE.test(next);
    const canClose = Boolean(prev) && !WHITESPACE_RE.test(prev);
    if (openPos === -1) {
      if (canOpen) {
        openPos = pos;
      }
    } else if (canClose) {
      pairs.push([openPos, pos]);
      openPos = -1;
    }
  }

  if (pairs.length === 0) {
    return line;
  }

  const insertBefore = new Set<number>();
  const insertAfter = new Set<number>();

  for (const [op, cl] of pairs) {
    const opPrev = prevCodePointChar(line, op);
    const opNext = nextCodePointChar(line, op + 2);
    if (
      opPrev &&
      !WHITESPACE_RE.test(opPrev) &&
      !PUNCT_OR_SYMBOL_RE.test(opPrev) &&
      opNext &&
      PUNCT_OR_SYMBOL_RE.test(opNext)
    ) {
      insertBefore.add(op);
    }

    const clPrev = prevCodePointChar(line, cl);
    const clNext = nextCodePointChar(line, cl + 2);
    if (
      clPrev &&
      PUNCT_OR_SYMBOL_RE.test(clPrev) &&
      clNext &&
      !WHITESPACE_RE.test(clNext) &&
      !PUNCT_OR_SYMBOL_RE.test(clNext)
    ) {
      insertAfter.add(cl + 2);
    }
  }

  if (insertBefore.size === 0 && insertAfter.size === 0) {
    return line;
  }

  let out = "";
  for (let i = 0; i < line.length; i++) {
    if (insertBefore.has(i)) out += " ";
    out += line[i];
    if (insertAfter.has(i + 1)) out += " ";
  }
  return out;
}

/**
 * Ensures blank lines separate block-level <details>/<summary> tags from inner Markdown
 * so remark-parse parses inner headings/lists/code/bold as proper Markdown instead of
 * absorbing them into a single raw HTML block.
 */
function normalizeDetailsLines(lines: string[]): string[] {
  const out: string[] = [];
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();

    // Standalone single-line `<details><summary>...</summary>body</details>`
    const singleLineMatch =
      /^<details(?:\s+(open)(?:="")?)?\s*>\s*(<summary\s*>[\s\S]*?<\/summary\s*>)?\s*([\s\S]+?)\s*<\/details\s*>$/i.exec(
        trimmed
      );
    if (singleLineMatch) {
      const openAttr = singleLineMatch[1] ? " open" : "";
      const summaryTag = singleLineMatch[2] || "";
      const body = singleLineMatch[3].trim();
      out.push(`<details${openAttr}>${summaryTag}`);
      out.push("");
      out.push(body);
      out.push("");
      out.push("</details>");
      continue;
    }

    if (DETAILS_CLOSE_RE.test(trimmed)) {
      if (out.length > 0 && out[out.length - 1].trim() !== "") {
        out.push("");
      }
      out.push(line);
      continue;
    }

    out.push(line);

    if (DETAILS_OPEN_RE.test(trimmed) || SUMMARY_BLOCK_RE.test(trimmed)) {
      const nextLine = i + 1 < lines.length ? lines[i + 1].trim() : "";
      if (
        nextLine !== "" &&
        !SUMMARY_BLOCK_RE.test(nextLine) &&
        !DETAILS_CLOSE_RE.test(nextLine)
      ) {
        out.push("");
      }
    }
  }
  return out;
}

/**
 * Applies a line/chunk transformer strictly outside fenced code blocks (``` or ~~~).
 */
function mapOutsideFences(
  input: string,
  transformNormalLines: (lines: string[]) => string
): string {
  const lines = input.split("\n");
  const out: string[] = [];
  let inFence = false;
  let fenceChar = "";
  let fenceLen = 0;
  let normalBuf: string[] = [];

  const flushNormal = () => {
    if (normalBuf.length === 0) return;
    out.push(transformNormalLines(normalBuf));
    normalBuf = [];
  };

  for (const line of lines) {
    const trimmed = line.trimStart();
    const indentLen = line.length - trimmed.length;
    const fenceMatch = indentLen <= 3 ? /^(`{3,}|~{3,})/.exec(trimmed) : null;
    if (!inFence && fenceMatch) {
      // CommonMark: backtick fence info string cannot contain backticks.
      const rest = trimmed.slice(fenceMatch[1].length);
      if (fenceMatch[1][0] !== "`" || !rest.includes("`")) {
        flushNormal();
        inFence = true;
        fenceChar = fenceMatch[1][0];
        fenceLen = fenceMatch[1].length;
        out.push(line);
        continue;
      }
    }
    if (inFence) {
      out.push(line);
      const closeRe = new RegExp(`^${fenceChar}{${fenceLen},}\\s*$`);
      if (indentLen <= 3 && closeRe.test(trimmed)) {
        inFence = false;
      }
      continue;
    }
    normalBuf.push(line);
  }
  flushNormal();
  return out.join("\n");
}

/**
 * Full preprocessing pipeline run before ReactMarkdown parses Markdown content.
 */
export function normalizeMarkdownContent(input: string): string {
  if (!input) return input;
  let text = normalizeMathDelimiters(input);
  const hasDetails = /<details[\s>]/i.test(text);
  const hasDelim = text.includes("**") || text.includes("~~");
  if (!hasDetails && !hasDelim) {
    return text;
  }
  return mapOutsideFences(text, (normalLines) => {
    const step1 = hasDetails ? normalizeDetailsLines(normalLines) : normalLines;
    if (!hasDelim) return step1.join("\n");
    return step1.map(normalizeCJKEmphasisFlankingLine).join("\n");
  });
}

function parseSafeSummaryChildren(raw: string): MdastNode[] {
  const trimmed = raw.trim();
  if (!trimmed) return [];
  const parts = trimmed.split(SUMMARY_INLINE_TOKEN_RE);
  if (parts.length === 1) {
    return [{ type: "text", value: trimmed }];
  }

  interface Frame {
    tag: string;
    openToken: string;
    children: MdastNode[];
  }
  const out: MdastNode[] = [];
  const stack: Frame[] = [];
  const target = () => (stack.length > 0 ? stack[stack.length - 1].children : out);

  for (const part of parts) {
    if (!part) continue;
    const openMatch = SUMMARY_OPEN_RE.exec(part);
    if (openMatch) {
      stack.push({ tag: openMatch[1].toLowerCase(), openToken: part, children: [] });
      continue;
    }
    const closeMatch = SUMMARY_CLOSE_RE.exec(part);
    if (closeMatch) {
      const closeTag = closeMatch[1].toLowerCase();
      let matchIdx = -1;
      for (let i = stack.length - 1; i >= 0; i--) {
        if (stack[i].tag === closeTag) {
          matchIdx = i;
          break;
        }
      }
      if (matchIdx !== -1) {
        while (stack.length - 1 > matchIdx) {
          const orphan = stack.pop()!;
          const parent = stack[stack.length - 1].children;
          parent.push({ type: "text", value: orphan.openToken }, ...orphan.children);
        }
        const matched = stack.pop()!;
        target().push({
          type: "safeHtmlInline",
          data: { hName: matched.tag },
          children: matched.children,
        });
      } else {
        target().push({ type: "text", value: part });
      }
      continue;
    }
    target().push({ type: "text", value: part });
  }

  while (stack.length > 0) {
    const orphan = stack.pop()!;
    const parent = stack.length > 0 ? stack[stack.length - 1].children : out;
    parent.push({ type: "text", value: orphan.openToken }, ...orphan.children);
  }
  return out;
}

function transformDetailsBlocks(children: MdastNode[]): MdastNode[] {
  interface DetailsFrame {
    openNode: MdastNode;
    isOpen: boolean;
    summaryNode: MdastNode | null;
    summaryOriginalNode: MdastNode | null;
    children: MdastNode[];
  }
  const out: MdastNode[] = [];
  const stack: DetailsFrame[] = [];
  const target = () => (stack.length > 0 ? stack[stack.length - 1].children : out);

  for (const child of children) {
    if (child.type === "html" && typeof child.value === "string") {
      const trimmed = child.value.trim();

      const openMatch = DETAILS_OPEN_RE.exec(trimmed);
      if (openMatch) {
        const isOpen = Boolean(openMatch[1]);
        const summaryRaw = openMatch[2];
        const summaryNode: MdastNode | null =
          summaryRaw !== undefined
            ? {
                type: "safeHtmlSummary",
                data: { hName: "summary" },
                children: parseSafeSummaryChildren(summaryRaw),
              }
            : null;
        stack.push({ openNode: child, isOpen, summaryNode, summaryOriginalNode: null, children: [] });
        continue;
      }

      if (stack.length > 0) {
        const summaryMatch = SUMMARY_BLOCK_RE.exec(trimmed);
        if (summaryMatch && !stack[stack.length - 1].summaryNode) {
          stack[stack.length - 1].summaryNode = {
            type: "safeHtmlSummary",
            data: { hName: "summary" },
            children: parseSafeSummaryChildren(summaryMatch[1]),
          };
          stack[stack.length - 1].summaryOriginalNode = child;
          continue;
        }
      }

      if (DETAILS_CLOSE_RE.test(trimmed) && stack.length > 0) {
        const frame = stack.pop()!;
        const bodyChildren = frame.summaryNode
          ? [frame.summaryNode, ...frame.children]
          : frame.children;
        target().push({
          type: "safeHtmlDetails",
          data: {
            hName: "details",
            hProperties: frame.isOpen ? { open: true } : {},
          },
          children: bodyChildren,
        });
        continue;
      }
    }

    target().push(child);
  }

  // Unwind unclosed <details> frames without dropping any content (important during streaming).
  while (stack.length > 0) {
    const orphan = stack.pop()!;
    const parent = stack.length > 0 ? stack[stack.length - 1].children : out;
    parent.push(
      orphan.openNode,
      ...(orphan.summaryOriginalNode ? [orphan.summaryOriginalNode] : []),
      ...orphan.children
    );
  }
  return out;
}

function transformSafeHtmlNodes(children: MdastNode[]): MdastNode[] {
  interface InlineFrame {
    tag: string;
    openNode: MdastNode;
    children: MdastNode[];
  }
  const out: MdastNode[] = [];
  const stack: InlineFrame[] = [];
  const target = () => (stack.length > 0 ? stack[stack.length - 1].children : out);

  for (const child of children) {
    if (child.type === "html" && typeof child.value === "string") {
      const trimmed = child.value.trim();

      if (VOID_BR_RE.test(trimmed)) {
        target().push({ type: "break" });
        continue;
      }
      if (MULTI_BR_RE.test(trimmed)) {
        const count = (trimmed.match(/<br\s*\/?>/gi) || []).length;
        for (let k = 0; k < count; k++) {
          target().push({ type: "break" });
        }
        continue;
      }
      if (VOID_HR_RE.test(trimmed)) {
        target().push({ type: "thematicBreak" });
        continue;
      }

      const openMatch = SAFE_INLINE_OPEN_RE.exec(trimmed);
      if (openMatch) {
        stack.push({ tag: openMatch[1].toLowerCase(), openNode: child, children: [] });
        continue;
      }

      const closeMatch = SAFE_INLINE_CLOSE_RE.exec(trimmed);
      if (closeMatch) {
        const closeTag = closeMatch[1].toLowerCase();
        let matchIdx = -1;
        for (let i = stack.length - 1; i >= 0; i--) {
          if (stack[i].tag === closeTag) {
            matchIdx = i;
            break;
          }
        }
        if (matchIdx !== -1) {
          while (stack.length - 1 > matchIdx) {
            const orphan = stack.pop()!;
            const parent = stack[stack.length - 1].children;
            parent.push(orphan.openNode, ...orphan.children);
          }
          const matched = stack.pop()!;
          target().push({
            type: "safeHtmlInline",
            data: { hName: matched.tag },
            children: matched.children,
          });
          continue;
        }
      }
    }

    target().push(child);
  }

  // Unwind unclosed inline tags without dropping content.
  while (stack.length > 0) {
    const orphan = stack.pop()!;
    const parent = stack.length > 0 ? stack[stack.length - 1].children : out;
    parent.push(orphan.openNode, ...orphan.children);
  }
  return out;
}

function transformContainer(node: MdastNode): void {
  if (!Array.isArray(node.children) || node.children.length === 0) {
    return;
  }
  let nextChildren = node.children;
  if (BLOCK_CONTAINER_TYPES.has(node.type)) {
    nextChildren = transformDetailsBlocks(nextChildren);
  }
  nextChildren = transformSafeHtmlNodes(nextChildren);
  node.children = nextChildren;

  for (const child of node.children) {
    transformContainer(child);
  }
}

/**
 * Remark plugin that safely converts strictly allowlisted zero-attribute HTML tags
 * (`<br>`, `<hr>`, `<kbd>`, `<sup>`, `<sub>`, `<mark>`, `<u>`, `<s>`, `<del>`, `<ins>`,
 * `<b>`, `<strong>`, `<i>`, `<em>`, `<small>`, and `<details>`/`<summary>`) in MDAST
 * into native HAST elements.
 *
 * All other HTML (including `<script>`, `<img>`, `<iframe`, tags with any attributes,
 * and programming generics like `Array<string>` or `<内容>`) is left untouched so
 * react-markdown escapes it safely as plain text without stripping generics.
 */
export function remarkSafeHtml() {
  return (tree: MdastNode) => {
    transformContainer(tree);
  };
}

// ---------------------------------------------------------------------------
// GFM autolink literal boundary hardening (remarkGfmSafeAutolinks)
// ---------------------------------------------------------------------------
// Upstream remark-gfm (micromark-extension-gfm-autolink-literal &
// mdast-util-gfm-autolink-literal) only terminates bare URLs on whitespace or
// `<`, causing bare `http(s)://...` and `www....` links to greedily swallow
// adjacent CJK text/punctuation, backtick code spans, quotes, or Markdown
// delimiters (e.g. `https://example.com/462（`branch`）`).
//
// This plugin replaces only the bare URL autolink constructs (`protocolAutolink`
// and `wwwAutolink`) with RFC 3986 / CJK-aware boundary rules while preserving
// GFM tables, strikethrough, tasklists, footnotes, email autolinks, balanced
// URL delimiters (e.g. Wikipedia `Rust_(programming_language)`), and explicit
// CommonMark links (`[text](url)` / `<url>`).

interface MicromarkEffectsLike {
  enter(type: string): void;
  exit(type: string): void;
  consume(code: number | null): void;
  check(construct: MicromarkConstructLike, ok: MicromarkState, nok: MicromarkState): MicromarkState;
  attempt(construct: MicromarkConstructLike, ok: MicromarkState, nok?: MicromarkState): MicromarkState;
}

type MicromarkState = (code: number | null) => MicromarkState | void;

interface MicromarkTokenLike {
  type: string;
  _balanced?: boolean;
  _gfmAutolinkLiteralWalkedInto?: boolean;
}

interface MicromarkContextLike {
  previous: number | null;
  events: Array<[string, MicromarkTokenLike, unknown]>;
}

interface MicromarkConstructLike {
  name?: string;
  partial?: boolean;
  tokenize: (
    this: MicromarkContextLike,
    effects: MicromarkEffectsLike,
    ok: MicromarkState,
    nok: MicromarkState
  ) => MicromarkState;
  previous?: (this: MicromarkContextLike, code: number | null) => boolean;
}

interface MicromarkExtensionLike {
  text?: Record<string, MicromarkConstructLike | MicromarkConstructLike[] | null | undefined>;
  [key: string]: unknown;
}

interface FromMarkdownExtensionLike {
  transforms?: unknown[];
  enter?: Record<string, unknown>;
  exit?: Record<string, unknown>;
}

const UNICODE_WORD_CHAR_RE = /[\p{L}\p{N}]/u;

function isAsciiAlpha(code: number | null): boolean {
  return (
    code !== null &&
    ((code >= 65 && code <= 90) || (code >= 97 && code <= 122))
  );
}

function isAsciiAlnum(code: number | null): boolean {
  return (
    code !== null &&
    ((code >= 48 && code <= 57) ||
      (code >= 65 && code <= 90) ||
      (code >= 97 && code <= 122))
  );
}

function isUnicodeWordCode(code: number | null): boolean {
  if (code === null || code < 128) return false;
  return UNICODE_WORD_CHAR_RE.test(String.fromCodePoint(code));
}

function isUnicodeSegmentStarter(code: number | null): boolean {
  // Allow non-ASCII path/query/fragment words right after `/`, `=`, or `#`
  // (e.g. `https://zh.wikipedia.org/wiki/人工智能`, `?q=中文&lang=zh`, `#背景`),
  // while still stopping prose attached directly to ASCII domains/IDs (`example.com查看`).
  return code === 47 || code === 61 || code === 35;
}

/**
 * Characters that unconditionally terminate a bare URL autolink literal:
 * EOF, control chars / line endings / ASCII space, DEL, non-ASCII non-word chars
 * (CJK punctuation, fullwidth brackets, arrows, Unicode whitespace/symbols),
 * plus RFC 3986 / Markdown delimiters `"`, `<`, `>`, `\`, `` ` ``, `|`.
 */
function isUrlHardStop(code: number | null): boolean {
  if (code === null) return true;
  if (code <= 32 || code === 127) return true;
  if (code > 127) return !isUnicodeWordCode(code);
  return (
    code === 34 || // "
    code === 60 || // <
    code === 62 || // >
    code === 92 || // \
    code === 96 || // `
    code === 124 // |
  );
}

/**
 * Stricter boundary for trail termination and unclosed-opener checks:
 * any non-ASCII char (including CJK letters like `的说明` after `)` or `**`)
 * terminates trailing punctuation cleanly.
 */
function isTrailEndCode(code: number | null): boolean {
  if (code === null) return true;
  if (code <= 32 || code >= 127) return true;
  return (
    code === 34 || // "
    code === 60 || // <
    code === 62 || // >
    code === 92 || // \
    code === 96 || // `
    code === 124 // |
  );
}

function isSimpleTrailCode(code: number | null): boolean {
  return (
    code === 33 || // !
    code === 39 || // '
    code === 41 || // )
    code === 42 || // *
    code === 44 || // ,
    code === 46 || // .
    code === 58 || // :
    code === 59 || // ;
    code === 63 || // ?
    code === 95 || // _
    code === 125 || // }
    code === 126 // ~
  );
}

function createUnclosedOpenerConstruct(openCode: number, closeCode: number): MicromarkConstructLike {
  return {
    partial: true,
    tokenize(effects, ok, nok) {
      let depth = 0;
      const scan: MicromarkState = (code) => {
        if (code === openCode) {
          depth++;
          effects.consume(code);
          return scan;
        }
        if (code === closeCode) {
          depth--;
          if (depth <= 0) {
            return nok(code);
          }
          effects.consume(code);
          return scan;
        }
        if (isTrailEndCode(code)) {
          return ok(code);
        }
        effects.consume(code);
        return scan;
      };
      return scan;
    },
  };
}

const UNCLOSED_PAREN_CONSTRUCT = createUnclosedOpenerConstruct(40, 41);
const UNCLOSED_BRACKET_CONSTRUCT = createUnclosedOpenerConstruct(91, 93);
const UNCLOSED_BRACE_CONSTRUCT = createUnclosedOpenerConstruct(123, 125);

const SAFE_TRAIL_CONSTRUCT: MicromarkConstructLike = {
  partial: true,
  tokenize(effects, ok, nok) {
    const trail: MicromarkState = (code) => {
      if (isTrailEndCode(code)) {
        return ok(code);
      }
      if (isSimpleTrailCode(code)) {
        effects.consume(code);
        return trail;
      }
      if (code === 38) {
        // &entity;
        effects.consume(code);
        return trailEntityStart;
      }
      if (code === 93) {
        // ] followed by (, [, or boundary
        effects.consume(code);
        return trailBracketAfter;
      }
      if (code === 40) {
        return effects.check(UNCLOSED_PAREN_CONSTRUCT, ok, nok)(code);
      }
      if (code === 91) {
        return effects.check(UNCLOSED_BRACKET_CONSTRUCT, ok, nok)(code);
      }
      if (code === 123) {
        return effects.check(UNCLOSED_BRACE_CONSTRUCT, ok, nok)(code);
      }
      return nok(code);
    };

    const trailBracketAfter: MicromarkState = (code) => {
      if (code === 40 || code === 91 || isTrailEndCode(code)) {
        return ok(code);
      }
      return trail(code);
    };

    const trailEntityStart: MicromarkState = (code) => {
      return isAsciiAlpha(code) ? trailEntityInside(code) : nok(code);
    };

    const trailEntityInside: MicromarkState = (code) => {
      if (code === 59) {
        effects.consume(code);
        return trail;
      }
      if (isAsciiAlpha(code)) {
        effects.consume(code);
        return trailEntityInside;
      }
      return nok(code);
    };

    return trail;
  },
};

const SAFE_WWW_PREFIX_CONSTRUCT: MicromarkConstructLike = {
  partial: true,
  tokenize(effects, ok, nok) {
    let size = 0;
    const prefixInside: MicromarkState = (code) => {
      if ((code === 87 || code === 119) && size < 3) {
        size++;
        effects.consume(code);
        return prefixInside;
      }
      if (code === 46 && size === 3) {
        effects.consume(code);
        return prefixAfter;
      }
      return nok(code);
    };
    const prefixAfter: MicromarkState = (code) => {
      return isAsciiAlnum(code) ? ok(code) : nok(code);
    };
    return prefixInside;
  },
};

const SAFE_DOMAIN_CONSTRUCT: MicromarkConstructLike = {
  partial: true,
  tokenize(effects, ok, nok) {
    let underscoreInLastSegment = false;
    let underscoreInLastLastSegment = false;
    let seen = false;

    const domainAfter: MicromarkState = (code) => {
      if (underscoreInLastLastSegment || underscoreInLastSegment || !seen) {
        return nok(code);
      }
      return ok(code);
    };

    const domainAtPunctuation: MicromarkState = (code) => {
      if (code === 95) {
        underscoreInLastSegment = true;
      } else {
        underscoreInLastLastSegment = underscoreInLastSegment;
        underscoreInLastSegment = false;
      }
      effects.consume(code);
      return domainInside;
    };

    const domainInside: MicromarkState = (code) => {
      if (code === 46 || code === 95) {
        return effects.check(SAFE_TRAIL_CONSTRUCT, domainAfter, domainAtPunctuation)(code);
      }
      if (isAsciiAlnum(code) || code === 45) {
        seen = true;
        effects.consume(code);
        return domainInside;
      }
      return domainAfter(code);
    };

    return domainInside;
  },
};

const SAFE_PATH_CONSTRUCT: MicromarkConstructLike = {
  partial: true,
  tokenize(effects, ok) {
    let openParen = 0;
    let closeParen = 0;
    let openBracket = 0;
    let closeBracket = 0;
    let openBrace = 0;
    let closeBrace = 0;
    let unicodeSegmentReady = false;
    let inUnicodeSegment = false;

    const consumeOpenParen: MicromarkState = (code) => {
      openParen++;
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      effects.consume(code);
      return pathInside;
    };

    const consumeOpenBracket: MicromarkState = (code) => {
      openBracket++;
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      effects.consume(code);
      return pathInside;
    };

    const consumeOpenBrace: MicromarkState = (code) => {
      openBrace++;
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      effects.consume(code);
      return pathInside;
    };

    // Consume an entire contiguous run of non-trailing simple trail chars in O(n)
    // once SAFE_TRAIL_CONSTRUCT proved the run is followed by a real URL char.
    const consumeMoreSimpleTrail: MicromarkState = (code) => {
      if (isSimpleTrailCode(code) || code === 93) {
        if (code === 41) closeParen++;
        else if (code === 93) closeBracket++;
        else if (code === 125) closeBrace++;
        effects.consume(code);
        return consumeMoreSimpleTrail;
      }
      return pathInside(code);
    };

    const consumeTrailRun: MicromarkState = (code) => {
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      if (code === 38) {
        effects.consume(code);
        return pathInside;
      }
      if (code === 41) closeParen++;
      else if (code === 93) closeBracket++;
      else if (code === 125) closeBrace++;
      effects.consume(code);
      return consumeMoreSimpleTrail;
    };

    const pathInside: MicromarkState = (code) => {
      if (isUrlHardStop(code)) {
        return ok(code);
      }
      if (code !== null && code > 127) {
        // Non-ASCII word char: only allowed when starting after `/`, `=`, `#` or continuing one.
        if (unicodeSegmentReady || inUnicodeSegment) {
          unicodeSegmentReady = false;
          inUnicodeSegment = true;
          effects.consume(code);
          return pathInside;
        }
        return ok(code);
      }
      if (code === 40) {
        if (openParen === closeParen) {
          return effects.check(UNCLOSED_PAREN_CONSTRUCT, ok, consumeOpenParen)(code);
        }
        return consumeOpenParen(code);
      }
      if (code === 91) {
        if (openBracket === closeBracket) {
          return effects.check(UNCLOSED_BRACKET_CONSTRUCT, ok, consumeOpenBracket)(code);
        }
        return consumeOpenBracket(code);
      }
      if (code === 123) {
        if (openBrace === closeBrace) {
          return effects.check(UNCLOSED_BRACE_CONSTRUCT, ok, consumeOpenBrace)(code);
        }
        return consumeOpenBrace(code);
      }
      if (code === 41 && closeParen < openParen) {
        closeParen++;
        unicodeSegmentReady = false;
        inUnicodeSegment = false;
        effects.consume(code);
        return pathInside;
      }
      if (code === 93 && closeBracket < openBracket) {
        closeBracket++;
        unicodeSegmentReady = false;
        inUnicodeSegment = false;
        effects.consume(code);
        return pathInside;
      }
      if (code === 125 && closeBrace < openBrace) {
        closeBrace++;
        unicodeSegmentReady = false;
        inUnicodeSegment = false;
        effects.consume(code);
        return pathInside;
      }
      if (isSimpleTrailCode(code) || code === 38 || code === 93) {
        return effects.check(SAFE_TRAIL_CONSTRUCT, ok, consumeTrailRun)(code);
      }
      unicodeSegmentReady = isUnicodeSegmentStarter(code);
      inUnicodeSegment = false;
      effects.consume(code);
      return pathInside;
    };

    return pathInside;
  },
};

function hasUnbalancedLabel(events: Array<[string, MicromarkTokenLike, unknown]>): boolean {
  let index = events.length;
  let result = false;
  while (index--) {
    const token = events[index][1];
    if ((token.type === "labelLink" || token.type === "labelImage") && !token._balanced) {
      result = true;
      break;
    }
    if (token._gfmAutolinkLiteralWalkedInto) {
      result = false;
      break;
    }
  }
  if (events.length > 0 && !result) {
    events[events.length - 1][1]._gfmAutolinkLiteralWalkedInto = true;
  }
  return result;
}

function previousSafeProtocol(code: number | null): boolean {
  return !isAsciiAlpha(code);
}

function previousSafeWww(code: number | null): boolean {
  return (
    code === null ||
    code <= 32 ||
    code > 127 ||
    code === 40 || // (
    code === 42 || // *
    code === 91 || // [
    code === 93 || // ]
    code === 95 || // _
    code === 126 // ~
  );
}

const SAFE_PROTOCOL_AUTOLINK: MicromarkConstructLike = {
  name: "safeProtocolAutolink",
  previous: previousSafeProtocol,
  tokenize(effects, ok, nok) {
    const self = this;
    let buffer = "";
    let seenSlash = false;

    const protocolAfter: MicromarkState = (code) => {
      effects.exit("literalAutolinkHttp");
      effects.exit("literalAutolink");
      return ok(code);
    };

    const afterProtocol: MicromarkState = (code) => {
      if (!isAsciiAlnum(code)) {
        return nok(code);
      }
      return effects.attempt(
        SAFE_DOMAIN_CONSTRUCT,
        effects.attempt(SAFE_PATH_CONSTRUCT, protocolAfter),
        nok
      )(code);
    };

    const protocolSlashes: MicromarkState = (code) => {
      if (code === 47) {
        effects.consume(code);
        if (seenSlash) {
          return afterProtocol;
        }
        seenSlash = true;
        return protocolSlashes;
      }
      return nok(code);
    };

    const protocolPrefix: MicromarkState = (code) => {
      if (isAsciiAlpha(code) && buffer.length < 5) {
        buffer += String.fromCodePoint(code!);
        effects.consume(code);
        return protocolPrefix;
      }
      if (code === 58) {
        const proto = buffer.toLowerCase();
        if (proto === "http" || proto === "https") {
          effects.consume(code);
          return protocolSlashes;
        }
      }
      return nok(code);
    };

    const protocolStart: MicromarkState = (code) => {
      if (
        (code === 72 || code === 104) &&
        previousSafeProtocol(self.previous) &&
        !hasUnbalancedLabel(self.events)
      ) {
        effects.enter("literalAutolink");
        effects.enter("literalAutolinkHttp");
        buffer += String.fromCodePoint(code);
        effects.consume(code);
        return protocolPrefix;
      }
      return nok(code);
    };

    return protocolStart;
  },
};

const SAFE_WWW_AUTOLINK: MicromarkConstructLike = {
  name: "safeWwwAutolink",
  previous: previousSafeWww,
  tokenize(effects, ok, nok) {
    const self = this;

    const wwwAfter: MicromarkState = (code) => {
      effects.exit("literalAutolinkWww");
      effects.exit("literalAutolink");
      return ok(code);
    };

    const wwwStart: MicromarkState = (code) => {
      if (
        (code !== 87 && code !== 119) ||
        !previousSafeWww(self.previous) ||
        hasUnbalancedLabel(self.events)
      ) {
        return nok(code);
      }
      effects.enter("literalAutolink");
      effects.enter("literalAutolinkWww");
      return effects.check(
        SAFE_WWW_PREFIX_CONSTRUCT,
        effects.attempt(
          SAFE_DOMAIN_CONSTRUCT,
          effects.attempt(SAFE_PATH_CONSTRUCT, wwwAfter),
          nok
        ),
        nok
      )(code);
    };

    return wwwStart;
  },
};

function stripGfmUrlAutolinkConstructs(extensions: MicromarkExtensionLike[]): void {
  for (let i = 0; i < extensions.length; i++) {
    const ext = extensions[i];
    if (!ext || typeof ext !== "object" || !ext.text) continue;
    let clonedText: MicromarkExtensionLike["text"] | null = null;
    for (const key of ["72", "104", "87", "119"]) {
      const entry = ext.text[key];
      if (!entry) continue;
      if (Array.isArray(entry)) {
        const filtered = entry.filter(
          (c) => c?.name !== "protocolAutolink" && c?.name !== "wwwAutolink"
        );
        if (filtered.length !== entry.length) {
          clonedText = clonedText ?? { ...ext.text };
          clonedText[key] = filtered;
        }
      } else if (entry.name === "protocolAutolink" || entry.name === "wwwAutolink") {
        clonedText = clonedText ?? { ...ext.text };
        delete clonedText[key];
      }
    }
    if (clonedText) {
      extensions[i] = { ...ext, text: clonedText };
    }
  }
}

const SKIP_AUTOLINK_PARENT_TYPES = new Set([
  "link",
  "linkReference",
  "definition",
  "inlineCode",
  "code",
  "html",
  "math",
  "inlineMath",
]);

function isValidGfmDomain(domain: string): boolean {
  if (!domain) return false;
  const parts = domain.split(".");
  const last = parts[parts.length - 1];
  const prev = parts.length >= 2 ? parts[parts.length - 2] : "";
  if (last.includes("_") || prev.includes("_")) return false;
  return true;
}

function hasUnclosedOpenerAhead(
  text: string,
  from: number,
  openCode: number,
  closeCode: number
): boolean {
  let depth = 0;
  let i = from;
  while (i < text.length) {
    const cp = text.codePointAt(i)!;
    const step = cp > 0xffff ? 2 : 1;
    if (cp === openCode) {
      depth++;
    } else if (cp === closeCode) {
      depth--;
      if (depth <= 0) return false;
    } else if (isTrailEndCode(cp)) {
      return true;
    }
    i += step;
  }
  return true;
}

function scanSafeBareUrlEnd(text: string, domainStart: number): number {
  let i = domainStart;
  if (i >= text.length || !isAsciiAlnum(text.charCodeAt(i))) {
    return -1;
  }
  while (i < text.length) {
    const ch = text.charCodeAt(i);
    if (isAsciiAlnum(ch) || ch === 45 || ch === 46 || ch === 95) {
      i++;
    } else {
      break;
    }
  }
  let domainEnd = i;
  while (
    domainEnd > domainStart &&
    (text.charCodeAt(domainEnd - 1) === 46 || text.charCodeAt(domainEnd - 1) === 95)
  ) {
    domainEnd--;
  }
  if (domainEnd <= domainStart || !isValidGfmDomain(text.slice(domainStart, domainEnd))) {
    return -1;
  }

  let openParen = 0;
  let closeParen = 0;
  let openBracket = 0;
  let closeBracket = 0;
  let openBrace = 0;
  let closeBrace = 0;
  let unicodeSegmentReady = false;
  let inUnicodeSegment = false;

  let cur = domainEnd;
  while (cur < text.length) {
    const cp = text.codePointAt(cur)!;
    const step = cp > 0xffff ? 2 : 1;
    if (isUrlHardStop(cp)) break;
    if (cp > 127) {
      if (unicodeSegmentReady || inUnicodeSegment) {
        unicodeSegmentReady = false;
        inUnicodeSegment = true;
        cur += step;
        continue;
      }
      break;
    }
    if (cp === 40) {
      if (openParen === closeParen && hasUnclosedOpenerAhead(text, cur, 40, 41)) break;
      openParen++;
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      cur++;
      continue;
    }
    if (cp === 91) {
      if (openBracket === closeBracket && hasUnclosedOpenerAhead(text, cur, 91, 93)) break;
      openBracket++;
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      cur++;
      continue;
    }
    if (cp === 123) {
      if (openBrace === closeBrace && hasUnclosedOpenerAhead(text, cur, 123, 125)) break;
      openBrace++;
      unicodeSegmentReady = false;
      inUnicodeSegment = false;
      cur++;
      continue;
    }
    if (cp === 41) closeParen++;
    else if (cp === 93) closeBracket++;
    else if (cp === 125) closeBrace++;

    unicodeSegmentReady = isUnicodeSegmentStarter(cp);
    inUnicodeSegment = false;
    cur++;
  }

  // Trim trailing punctuation / unbalanced closers / trailing &entity;
  let end = cur;
  while (end > domainEnd) {
    const ch = text.charCodeAt(end - 1);
    if (ch === 41) {
      if (closeParen > openParen) {
        closeParen--;
        end--;
        continue;
      }
      break;
    }
    if (ch === 93) {
      if (closeBracket > openBracket) {
        closeBracket--;
        end--;
        continue;
      }
      break;
    }
    if (ch === 125) {
      if (closeBrace > openBrace) {
        closeBrace--;
        end--;
        continue;
      }
      break;
    }
    if (ch === 59) {
      // Check trailing &entity;
      let j = end - 2;
      while (j >= domainEnd && isAsciiAlpha(text.charCodeAt(j))) j--;
      if (j >= domainEnd && j < end - 2 && text.charCodeAt(j) === 38) {
        end = j;
        continue;
      }
      end--;
      continue;
    }
    if (isSimpleTrailCode(ch)) {
      end--;
      continue;
    }
    break;
  }

  return end;
}

const FALLBACK_AUTOLINK_TRIGGER_RE =
  /(https?:\/\/|www\.|mailto:[\w+\-.]+@[\w-]+(?:\.[\w-]+)+|xmpp:[\w+\-.]+@[\w-]+(?:\.[\w-]+)+(?:\/(?:[\w\-/]|\.(?=[\dA-Za-z]))*)?|[\w+\-.]+@[\w-]+(?:\.[\w-]+)+)/gi;

function splitTextNodeWithSafeAutolinks(value: string): MdastNode[] | null {
  if (!value.includes("://") && !value.includes("@") && !/[wW]{3}\./.test(value)) {
    return null;
  }

  const nodes: MdastNode[] = [];
  let cursor = 0;
  FALLBACK_AUTOLINK_TRIGGER_RE.lastIndex = 0;

  let match: RegExpExecArray | null;
  while ((match = FALLBACK_AUTOLINK_TRIGGER_RE.exec(value)) !== null) {
    const start = match.index;
    if (start < cursor) continue;
    const token = match[0];
    const lower = token.toLowerCase();
    const prevCode = start > 0 ? value.codePointAt(start - 1) ?? null : null;

    if (lower === "http://" || lower === "https://") {
      if (!previousSafeProtocol(prevCode)) continue;
      const end = scanSafeBareUrlEnd(value, start + token.length);
      if (end <= start + token.length) continue;
      const urlText = value.slice(start, end);
      if (start > cursor) nodes.push({ type: "text", value: value.slice(cursor, start) });
      nodes.push({
        type: "link",
        title: null,
        url: urlText,
        children: [{ type: "text", value: urlText }],
      });
      cursor = end;
      FALLBACK_AUTOLINK_TRIGGER_RE.lastIndex = end;
      continue;
    }

    if (lower === "www.") {
      if (!previousSafeWww(prevCode)) continue;
      const end = scanSafeBareUrlEnd(value, start);
      if (end <= start + 4) continue;
      const urlText = value.slice(start, end);
      if (start > cursor) nodes.push({ type: "text", value: value.slice(cursor, start) });
      nodes.push({
        type: "link",
        title: null,
        url: `http://${urlText}`,
        children: [{ type: "text", value: urlText }],
      });
      cursor = end;
      FALLBACK_AUTOLINK_TRIGGER_RE.lastIndex = end;
      continue;
    }

    // Email / mailto: / xmpp: fallback (e.g. `[dev@example.com]`)
    if (prevCode !== null && (isAsciiAlnum(prevCode) || prevCode === 43 || prevCode === 45 || prevCode === 46 || prevCode === 95 || prevCode === 47 || prevCode === 64)) {
      continue;
    }
    const atIdx = token.indexOf("@");
    const labelPart = token.slice(atIdx + 1).split("/")[0];
    if (/[\d\-_]$/.test(labelPart)) continue;

    const href =
      lower.startsWith("mailto:") || lower.startsWith("xmpp:") ? token : `mailto:${token}`;
    if (start > cursor) nodes.push({ type: "text", value: value.slice(cursor, start) });
    nodes.push({
      type: "link",
      title: null,
      url: href,
      children: [{ type: "text", value: token }],
    });
    cursor = start + token.length;
    FALLBACK_AUTOLINK_TRIGGER_RE.lastIndex = cursor;
  }

  if (nodes.length === 0) return null;
  if (cursor < value.length) {
    nodes.push({ type: "text", value: value.slice(cursor) });
  }
  return nodes;
}

function transformSafeGfmAutolinks(tree: MdastNode): void {
  const visit = (node: MdastNode): void => {
    if (SKIP_AUTOLINK_PARENT_TYPES.has(node.type) || !Array.isArray(node.children)) {
      return;
    }
    let mutated = false;
    const nextChildren: MdastNode[] = [];
    for (const child of node.children) {
      if (child.type === "text" && typeof child.value === "string") {
        const replaced = splitTextNodeWithSafeAutolinks(child.value);
        if (replaced) {
          nextChildren.push(...replaced);
          mutated = true;
          continue;
        }
      } else {
        visit(child);
      }
      nextChildren.push(child);
    }
    if (mutated) {
      node.children = nextChildren;
    }
  };
  visit(tree);
}

function replaceGfmAutolinkLiteralTransform(extensions: unknown[]): void {
  for (const item of extensions) {
    if (Array.isArray(item)) {
      replaceGfmAutolinkLiteralTransform(item);
      continue;
    }
    if (!item || typeof item !== "object") continue;
    const ext = item as FromMarkdownExtensionLike;
    if (
      ext.enter &&
      ext.exit &&
      "literalAutolinkHttp" in ext.enter &&
      "literalAutolinkHttp" in ext.exit &&
      Array.isArray(ext.transforms)
    ) {
      ext.transforms = [transformSafeGfmAutolinks];
    }
  }
}

/**
 * Remark plugin that must be registered after `remarkGfm`. Replaces GFM's
 * overly greedy bare URL autolink literal parser with a boundary-safe version
 * that stops before CJK punctuation/attached prose, backticks, quotes, and
 * unclosed delimiters while keeping Unicode paths, bracketed literals, and
 * balanced URL parens/brackets intact.
 */
export function remarkGfmSafeAutolinks(this: { data(): unknown }): void {
  const data = this.data() as Record<string, unknown> | undefined;
  if (!data || typeof data !== "object") return;
  const micromarkExtensions = data.micromarkExtensions as MicromarkExtensionLike[] | undefined;
  if (Array.isArray(micromarkExtensions)) {
    stripGfmUrlAutolinkConstructs(micromarkExtensions);
    micromarkExtensions.push({
      text: {
        72: SAFE_PROTOCOL_AUTOLINK,
        104: SAFE_PROTOCOL_AUTOLINK,
        87: SAFE_WWW_AUTOLINK,
        119: SAFE_WWW_AUTOLINK,
      },
    });
  }
  const fromMarkdownExtensions = data.fromMarkdownExtensions as unknown[] | undefined;
  if (Array.isArray(fromMarkdownExtensions)) {
    replaceGfmAutolinkLiteralTransform(fromMarkdownExtensions);
  }
}
