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
  remarkGfmSafeAutolinks,
  remarkSafeHtml,
} from "../src/utils/markdown.ts";

function renderMd(input) {
  const normalized = normalizeMarkdownContent(input);
  return renderToStaticMarkup(
    React.createElement(
      ReactMarkdown,
      { remarkPlugins: [remarkGfm, remarkGfmSafeAutolinks, remarkMath, remarkSafeHtml] },
      normalized
    )
  );
}

test("renders <br> variants as real line breaks inside GFM tables and prose", () => {
  const md = [
    "| 所在场景 | 怎么发才能继续聊 | 回复身份 |",
    "| --- | --- | --- |",
    "| 同事群 · 有 Bot | ① 直接发消息（免 `/a`） <br>② 发 `/a <内容>` | ① Bot 无按钮隐私卡片<br>② **本人身份**回原话题 |",
    "| 变体测试 | a<br/>b<br />c<BR>d | x<br><br>y |",
  ].join("\n");

  const html = renderMd(md);
  assert.doesNotMatch(html, /&lt;br\s*\/?&gt;/i, "should not render literal <br> text");
  assert.match(html, /免 <code>\/a<\/code>） <br\/>\n② 发 <code>\/a &lt;内容&gt;<\/code>/);
  assert.match(html, /隐私卡片<br\/>\n② <strong>本人身份<\/strong>回原话题/);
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

test("stops bare URL autolinks cleanly before CJK text, CJK punctuation, backticks, and unclosed delimiters", () => {
  // Exact regression case from PR link followed by fullwidth parens and inline code
  const prLine =
    "- **PR 链接**：https://github.com/example/project-cli/pull/462（`feat/subset-filter` → `main`，commit `a24332cc`，版本 `0.12.233`）";
  const prHtml = renderMd(prLine);
  assert.match(
    prHtml,
    /<a href="https:\/\/github\.com\/example\/project-cli\/pull\/462">https:\/\/github\.com\/example\/project-cli\/pull\/462<\/a>（<code>feat\/subset-filter<\/code> → <code>main<\/code>，commit <code>a24332cc<\/code>，版本 <code>0\.12\.233<\/code>）/
  );

  // Adjacent CJK text / punctuation / backtick / ASCII unclosed parens & brackets
  assert.match(
    renderMd("访问 https://example.com查看详情"),
    /<p>访问 <a href="https:\/\/example\.com">https:\/\/example\.com<\/a>查看详情<\/p>/
  );
  assert.match(
    renderMd("详情见 https://example.com/foo，谢谢。"),
    /<p>详情见 <a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a>，谢谢。<\/p>/
  );
  assert.match(
    renderMd("地址：https://example.com/foo。"),
    /<p>地址：<a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a>。<\/p>/
  );
  assert.match(
    renderMd("链接 https://example.com/462`code` 结束"),
    /<p>链接 <a href="https:\/\/example\.com\/462">https:\/\/example\.com\/462<\/a><code>code<\/code> 结束<\/p>/
  );
  assert.match(
    renderMd("链接 https://example.com/462(`feat/foo` → `master`)"),
    /<p>链接 <a href="https:\/\/example\.com\/462">https:\/\/example\.com\/462<\/a>\(<code>feat\/foo<\/code> → <code>master<\/code>\)<\/p>/
  );
  assert.match(
    renderMd("工单 https://example.com/462(已完成) 和 https://example.com/462[详见下]"),
    /<p>工单 <a href="https:\/\/example\.com\/462">https:\/\/example\.com\/462<\/a>\(已完成\) 和 <a href="https:\/\/example\.com\/462">https:\/\/example\.com\/462<\/a>\[详见下\]<\/p>/
  );
  assert.match(
    renderMd("(https://example.com/foo)的说明"),
    /<p>\(<a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a>\)的说明<\/p>/
  );
  assert.match(
    renderMd("**https://example.com/foo**后文"),
    /<p><strong><a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a><\/strong>后文<\/p>/
  );
  assert.match(
    renderMd("~~https://example.com/foo~~后文"),
    /<p><del><a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a><\/del>后文<\/p>/
  );
  assert.match(
    renderMd("https://example.com/foo.(说明) 与 https://example.com/foo**(重点)** 与 https://example.com/foo*(斜体)*"),
    /<p><a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a>\.\(说明\) 与 <a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a>\s*<strong>\(重点\)<\/strong> 与 <a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a>\*\(斜体\)\*<\/p>/
  );
  assert.match(
    renderMd("**https://example.com/foo/**后文"),
    /<p><strong><a href="https:\/\/example\.com\/foo\/">https:\/\/example\.com\/foo\/<\/a><\/strong>\s*后文<\/p>/
  );
  assert.match(
    renderMd("（www.example.com/foo（说明））"),
    /<p>（<a href="http:\/\/www\.example\.com\/foo">www\.example\.com\/foo<\/a>（说明））<\/p>/
  );
  assert.match(
    renderMd("本地服务 http://localhost:7788/api/v1/ping（正常）与 http://127.0.0.1:7788/healthz，OK"),
    /<p>本地服务 <a href="http:\/\/localhost:7788\/api\/v1\/ping">http:\/\/localhost:7788\/api\/v1\/ping<\/a>（正常）与 <a href="http:\/\/127\.0\.0\.1:7788\/healthz">http:\/\/127\.0\.0\.1:7788\/healthz<\/a>，OK<\/p>/
  );
  // Protocol/www placeholders without valid ASCII domain stay plain text
  assert.match(
    renderMd("前缀需为 https://（不可省略）或 www.测试"),
    /<p>前缀需为 https:\/\/（不可省略）或 www\.测试<\/p>/
  );
});

test("preserves valid complex URLs, balanced delimiters, inline code, emails, and explicit links", () => {
  // Balanced parens, query params, underscores, tildes, asterisks, brackets, braces
  assert.match(
    renderMd("参考 https://en.wikipedia.org/wiki/Rust_(programming_language)的说明"),
    /<p>参考 <a href="https:\/\/en\.wikipedia\.org\/wiki\/Rust_\(programming_language\)">https:\/\/en\.wikipedia\.org\/wiki\/Rust_\(programming_language\)<\/a>的说明<\/p>/
  );
  assert.match(
    renderMd("(https://en.wikipedia.org/wiki/Rust_(programming_language))的说明"),
    /<p>\(<a href="https:\/\/en\.wikipedia\.org\/wiki\/Rust_\(programming_language\)">https:\/\/en\.wikipedia\.org\/wiki\/Rust_\(programming_language\)<\/a>\)的说明<\/p>/
  );
  assert.match(
    renderMd("接口 https://example.com/api/_v1_/users?a=1&b=2#L10-L20 和 https://example.com/a~b~c"),
    /<p>接口 <a href="https:\/\/example\.com\/api\/_v1_\/users\?a=1&amp;b=2#L10-L20">https:\/\/example\.com\/api\/_v1_\/users\?a=1&amp;b=2#L10-L20<\/a> 和 <a href="https:\/\/example\.com\/a~b~c">https:\/\/example\.com\/a~b~c<\/a><\/p>/
  );
  assert.match(
    renderMd("模板 https://api.example.com/items?filter[a]=1&b={id}（说明）"),
    /<p>模板 <a href="https:\/\/api\.example\.com\/items\?filter%5Ba%5D=1&amp;b=%7Bid%7D">https:\/\/api\.example\.com\/items\?filter\[a\]=1&amp;b=\{id\}<\/a>（说明）<\/p>/
  );
  // Explicit links, angle-bracket autolinks (including Unicode paths), code spans, and emails remain intact
  assert.match(
    renderMd("[维基](https://zh.wikipedia.org/wiki/人工智能) 与 <https://zh.wikipedia.org/wiki/人工智能>"),
    /<p><a href="https:\/\/zh\.wikipedia\.org\/wiki\/%E4%BA%BA%E5%B7%A5%E6%99%BA%E8%83%BD">维基<\/a> 与 <a href="https:\/\/zh\.wikipedia\.org\/wiki\/%E4%BA%BA%E5%B7%A5%E6%99%BA%E8%83%BD">https:\/\/zh\.wikipedia\.org\/wiki\/人工智能<\/a><\/p>/
  );
  assert.match(
    renderMd("[看 https://a.com 详情](https://b.com) 与 `https://a.com（内联代码）`"),
    /<p><a href="https:\/\/b\.com">看 https:\/\/a\.com 详情<\/a> 与 <code>https:\/\/a\.com（内联代码）<\/code><\/p>/
  );
  assert.match(
    renderMd("联系 dev@example.com（工作日）或 http@example.com（备用）"),
    /<p>联系 <a href="mailto:dev@example\.com">dev@example\.com<\/a>（工作日）或 <a href="mailto:http@example\.com">http@example\.com<\/a>（备用）<\/p>/
  );
  assert.match(
    renderMd("(**https://example.com/foo**)的说明 与 \"https://example.com/bar\"后文"),
    /<p>\(<strong><a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a><\/strong>\)的说明 与 &quot;<a href="https:\/\/example\.com\/bar">https:\/\/example\.com\/bar<\/a>&quot;后文<\/p>/
  );
  assert.match(
    renderMd("认证 https://user:pass@example.com/foo（示例）"),
    /<p>认证 <a href="https:\/\/user:pass@example\.com\/foo">https:\/\/user:pass@example\.com\/foo<\/a>（示例）<\/p>/
  );
  // Inline <br> right after URL still renders as <br/>
  assert.match(
    renderMd("https://example.com/foo<br>下一行"),
    /<p><a href="https:\/\/example\.com\/foo">https:\/\/example\.com\/foo<\/a><br\/>\n下一行<\/p>/
  );
  // Bare Unicode path / query / fragment URLs work while still stopping at CJK punctuation
  assert.match(
    renderMd("词条 https://zh.wikipedia.org/wiki/人工智能（维基）与 https://example.com/search?q=中文&lang=zh，结果"),
    /<p>词条 <a href="https:\/\/zh\.wikipedia\.org\/wiki\/%E4%BA%BA%E5%B7%A5%E6%99%BA%E8%83%BD">https:\/\/zh\.wikipedia\.org\/wiki\/人工智能<\/a>（维基）与 <a href="https:\/\/example\.com\/search\?q=%E4%B8%AD%E6%96%87&amp;lang=zh">https:\/\/example\.com\/search\?q=中文&amp;lang=zh<\/a>，结果<\/p>/
  );
  assert.match(
    renderMd("章节 https://example.com/doc#背景说明（见下）"),
    /<p>章节 <a href="https:\/\/example\.com\/doc#%E8%83%8C%E6%99%AF%E8%AF%B4%E6%98%8E">https:\/\/example\.com\/doc#背景说明<\/a>（见下）<\/p>/
  );
  // Bracketed bare URLs & emails that do not form Markdown links still autolink safely
  assert.match(
    renderMd("[https://example.com] 与 [https://example.com/462（说明）] 与 [dev@example.com]"),
    /<p>\[<a href="https:\/\/example\.com">https:\/\/example\.com<\/a>\] 与 \[<a href="https:\/\/example\.com\/462">https:\/\/example\.com\/462<\/a>（说明）\] 与 \[<a href="mailto:dev@example\.com">dev@example\.com<\/a>\]<\/p>/
  );
  // Linear-time guard against repeated trailing punctuation runs (no quadratic blowup)
  const t0 = performance.now();
  const stressHtml = renderMd(`https://example.com/${"}".repeat(8000)}a`);
  const elapsedMs = performance.now() - t0;
  assert.match(stressHtml, /<a href="https:\/\/example\.com\//);
  assert.ok(elapsedMs < 200, `expected linear-time parsing (<200ms), got ${elapsedMs.toFixed(1)}ms`);
});
