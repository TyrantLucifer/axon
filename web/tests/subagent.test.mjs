import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { getEngineDisplayName, normalizeEngineKey } from "../src/utils/subagent.ts";

test("normalizeEngineKey and getEngineDisplayName support all 6 public engines and aliases", () => {
  const cases = [
    ["claude", "claude", "Claude"],
    ["claude-code", "claude", "Claude"],
    ["codex", "codex", "Codex"],
    ["pi", "pi", "Pi"],
    ["gemini", "gemini", "Gemini"],
    ["gemini-cli", "gemini", "Gemini"],
    ["agy", "agy", "Antigravity"],
    ["antigravity", "agy", "Antigravity"],
    ["deepseek", "deepseek", "DeepSeek"],
    ["dsh", "deepseek", "DeepSeek"],
    ["deepseek-harness", "deepseek", "DeepSeek"],
  ];

  for (const [input, expectedKey, expectedLabel] of cases) {
    assert.equal(normalizeEngineKey(input), expectedKey, `normalizeEngineKey(${input})`);
    assert.equal(getEngineDisplayName(input), expectedLabel, `getEngineDisplayName(${input})`);
  }
});

test("styles.css defines worker chips, engine dots, and subagent badges for all 6 engines", () => {
  const css = readFileSync(new URL("../src/styles.css", import.meta.url), "utf8");
  for (const engine of ["claude", "codex", "pi", "gemini", "agy", "deepseek"]) {
    assert.match(css, new RegExp(`--chip-${engine}-fg:`), `missing --chip-${engine}-fg`);
    assert.match(css, new RegExp(`\\.worker-chip\\.w-${engine}\\b`), `missing .worker-chip.w-${engine}`);
    assert.match(css, new RegExp(`\\.engine-dot\\.w-${engine}\\b`), `missing .engine-dot.w-${engine}`);
    assert.match(
      css,
      new RegExp(`\\.subagent-engine-badge\\.engine-${engine}\\b`),
      `missing .subagent-engine-badge.engine-${engine}`
    );
  }
  for (const target of ["claude", "codex", "pi", "gemini", "agy", "deepseek"]) {
    assert.match(css, new RegExp(`\\.ext-dot\\.t-${target}\\b`), `missing .ext-dot.t-${target}`);
    assert.match(css, new RegExp(`\\.ext-eng-toggle\\.on\\.t-${target}\\b`), `missing .ext-eng-toggle.on.t-${target}`);
  }
});
