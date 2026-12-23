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
