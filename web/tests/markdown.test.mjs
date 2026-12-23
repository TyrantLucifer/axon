import test from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import remarkMath from "remark-math";

import {
  normalizeCJKEmphasisFlankingLine,
  normalizeMarkdownContent,
  normalizeMathDelimiters,
  remarkSafeHtml,
} from "../src/utils/markdown.ts";

function renderMd(input) {
  const normalized = normalizeMarkdownContent(input);
  return renderToStaticMarkup(
    React.createElement(
      ReactMarkdown,
      { remarkPlugins: [remarkGfm, remarkMath, remarkSafeHtml] },
      normalized
    )
  );
}

test("renders <br> variants as real line breaks inside GFM tables and prose", () => {
  const md = [
    "| 所在场景 | 怎么发才能继续聊 | 回复身份 |",
    "| --- | --- | --- |",
    "| 同事群 · 有 Bot | ① 直接发消息（免 `/a`） <br>② 发 `/a <内容>` | ① Bot 无按钮隐私卡片<br>② **话题回复**回原话题 |",
    "| 变体测试 | a<br/>b<br />c<BR>d | x<br><br>y |",
  ].join("\n");

  const html = renderMd(md);
  assert.doesNotMatch(html, /&lt;br\s*\/?&gt;/i, "should not render literal <br> text");
  assert.match(html, /免 <code>\/a<\/code>） <br\/>\n② 发 <code>\/a &lt;内容&gt;<\/code>/);
  assert.match(html, /隐私卡片<br\/>\n② <strong>话题回复<\/strong>回原话题/);
  assert.match(html, /a<br\/>\nb<br\/>\nc<br\/>\nd/);
  assert.match(html, /x<br\/>\n<br\/>\ny/);
});

test("renders standalone <br> and <hr> blocks while preserving <br> inside code spans and fences", () => {
  const md = [
    "第一段",
    "",
    "<br>",
    "",
    "<hr/>",
    "",
    "行内代码 `<br>` 与双反引号 ``a `<br>` b`` 保持原样",
    "",
    "```html",
    "<br><hr><kbd>K</kbd>",
    "```",
  ].join("\n");

  const html = renderMd(md);
  assert.match(html, /<p>第一段<\/p>\n<br\/>\s+<hr\/>/);
  assert.match(html, /<code>&lt;br&gt;<\/code>/);
  assert.match(html, /<code>a `&lt;br&gt;` b<\/code>/);
  assert.match(html, /<code class="language-html">&lt;br&gt;&lt;hr&gt;&lt;kbd&gt;K&lt;\/kbd&gt;\n<\/code>/);
});

test("renders allowlisted zero-attribute inline HTML tags including nesting and mixed Markdown", () => {
  const md =
    "按 <kbd>Cmd</kbd>+<kbd>K</kbd>，公式 H<sub>2</sub>O / x<sup>2</sup>，<mark>**重点**</mark>，<u>下划线</u>，<b>粗<i>斜</i></b>";
  const html = renderMd(md);
  assert.match(html, /<kbd>Cmd<\/kbd>\+<kbd>K<\/kbd>/);
  assert.match(html, /H<sub>2<\/sub>O \/ x<sup>2<\/sup>/);
  assert.match(html, /<mark><strong>重点<\/strong><\/mark>/);
  assert.match(html, /<u>下划线<\/u>/);
  assert.match(html, /<b>粗<i>斜<\/i><\/b>/);
});

test("renders <details> and <summary> blocks across blank-line, compact, and single-line layouts", () => {
  const compact = [
    "<details open>",
    "<summary><b>展开详情</b></summary>",
    "正文 **加粗** 与 `code`",
    "</details>",
  ].join("\n");
  const htmlCompact = renderMd(compact);
  assert.match(
    htmlCompact,
    /<details open=""><summary><b>展开详情<\/b><\/summary><p>正文 <strong>加粗<\/strong> 与 <code>code<\/code><\/p><\/details>/
  );

  const singleLine = "<details><summary>单行标题</summary>内容 **加粗**</details>";
  const htmlSingle = renderMd(singleLine);
  assert.match(
    htmlSingle,
    /<details><summary>单行标题<\/summary><p>内容 <strong>加粗<\/strong><\/p><\/details>/
  );
});

test("handles unclosed streaming HTML tags gracefully without losing content", () => {
  const htmlInline = renderMd("正在输入 <kbd>Cmd 还没闭合");
  assert.match(htmlInline, /&lt;kbd&gt;Cmd 还没闭合/);

  const htmlDetails = renderMd("<details>\n<summary>标题</summary>\n\n流式正文还在输出");
  assert.match(htmlDetails, /流式正文还在输出/);
});

test("blocks XSS payloads and preserves programming generics like Array<string> verbatim", () => {
  const md = [
    "恶意 <script>alert(1)</script> 和 <img src=x onerror=alert(1)>",
    "带属性 <br onclick=\"alert(1)\"> 和 <kbd style=\"color:red\">X</kbd>",
    "<details onclick=\"alert(1)\"><summary>bad</summary>\n\n内容\n\n</details>",
    "<details><summary><script>alert(1)</script></summary>\n\n安全正文\n\n</details>",
    "泛型 Array<string> 与 Vec<T> 与命令 /a <内容>",
  ].join("\n\n");

  const html = renderMd(md);
  assert.doesNotMatch(html, /<script[\s>]/i);
  assert.doesNotMatch(html, /<img[\s>]/i);
  assert.doesNotMatch(html, /<[a-z][^>]*\son(?:click|error)=/i);
  assert.doesNotMatch(html, /<[a-z][^>]*\sstyle=/i);
  assert.match(html, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.match(html, /&lt;br onclick=&quot;alert\(1\)&quot;&gt;/);
  assert.match(html, /<details><summary>&lt;script&gt;alert\(1\)&lt;\/script&gt;<\/summary><p>安全正文<\/p><\/details>/);
  assert.match(html, /Array&lt;string&gt;/);
  assert.match(html, /Vec&lt;T&gt;/);
  assert.match(html, /\/a &lt;内容&gt;/);
});

test("fixes CommonMark CJK punctuation/code flanking for **bold** and ~~strike~~ without touching normal text", () => {
  const html = renderMd("测试**「加粗」**和**（括号）**正常吗？以及**`code`**后面和~~「删除」~~后面");
  assert.match(html, /<strong>「加粗」<\/strong>/);
  assert.match(html, /<strong>（括号）<\/strong>/);
  assert.match(html, /<strong><code>code<\/code><\/strong>/);
  assert.match(html, /<del>「删除」<\/del>/);
  assert.doesNotMatch(html, /\*\*/);
  assert.doesNotMatch(html, /~~/);

  // Normal CJK bold without adjacent punctuation keeps no extra spaces
  assert.equal(normalizeCJKEmphasisFlankingLine("中文**加粗**中文"), "中文**加粗**中文");
  // Unmatched delimiter (e.g. Python exponentiation) stays untouched
  assert.equal(normalizeCJKEmphasisFlankingLine("x**(a+b)"), "x**(a+b)");
  // Inline code and math stay untouched
  assert.equal(normalizeCJKEmphasisFlankingLine("`测试**「代码」**后`"), "`测试**「代码」**后`");
  assert.equal(normalizeCJKEmphasisFlankingLine("公式 $x**(a+b)**y$ 结束"), "公式 $x**(a+b)**y$ 结束");
});

test("normalizeMathDelimiters skips multi-backtick code spans and fenced code blocks", () => {
  const input = [
    "行内公式 \\(a+b\\) 与代码 ``\\(not_math\\) ` tick``",
    "```tex",
    "\\[x+y\\]",
    "```",
  ].join("\n");
  const out = normalizeMathDelimiters(input);
  assert.match(out, /行内公式 \$a\+b\$ 与代码 ``\\\(not_math\\\) ` tick``/);
  assert.match(out, /```tex\n\\\[x\+y\\\]\n```/);
});
