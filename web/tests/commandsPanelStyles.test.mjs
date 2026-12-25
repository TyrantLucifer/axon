import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const webSrc = path.resolve(__dirname, "../src");

function collectDefinedCssClasses() {
  const cssFiles = [
    path.join(webSrc, "styles.css"),
    path.join(webSrc, "design/v1.css"),
    path.join(webSrc, "design/overhaul.css"),
  ];
  const defined = new Set();
  for (const file of cssFiles) {
    const css = readFileSync(file, "utf8");
    for (const match of css.matchAll(/\.([a-zA-Z_-][a-zA-Z0-9_-]*)/g)) {
      defined.add(match[1]);
    }
  }
  return defined;
}

function collectUsedStaticClasses(tsx) {
  const used = new Set();
  for (const match of tsx.matchAll(/className="([^"]+)"/g)) {
    for (const cls of match[1].trim().split(/\s+/)) {
      if (cls) used.add(cls);
    }
  }
  for (const match of tsx.matchAll(/className=\{`([^`]+)`\}/g)) {
    const stripped = match[1].replace(/\$\{[^}]+\}/g, " ");
    for (const cls of stripped.trim().split(/\s+/)) {
      if (cls) used.add(cls);
    }
  }
  return used;
}

test("CommandsPanel references only defined design-system and cmd-* CSS classes", () => {
  const defined = collectDefinedCssClasses();
  const tsx = readFileSync(path.join(webSrc, "features/settings/CommandsPanel.tsx"), "utf8");
  const used = collectUsedStaticClasses(tsx);

  assert.ok(used.size > 15, `expected CommandsPanel to use CSS classes, got ${used.size}`);

  const missing = Array.from(used)
    .filter((cls) => !defined.has(cls))
    .sort();

  assert.deepEqual(
    missing,
    [],
    `CommandsPanel references undefined CSS classes: ${missing.join(", ")}`
  );
});
