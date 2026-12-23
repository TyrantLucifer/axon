import type { Session } from "../../types";

export type CategoryFilterKey = string;

export interface CategoryMeta {
  label: string;
  shortLabel: string;
  className: string;
}

export interface CategoryTabOption {
  key: CategoryFilterKey;
  label: string;
  count: number;
  isNoise?: boolean;
}

export const BUILTIN_CATEGORY_META: Record<string, CategoryMeta> = {
  coding: { label: "研发编码", shortLabel: "编码", className: "cat-coding" },
  debug: { label: "排障值班", shortLabel: "排障", className: "cat-debug" },
  research: { label: "调研问答", shortLabel: "调研", className: "cat-research" },
  ops: { label: "数据运维", shortLabel: "运维", className: "cat-ops" },
  delegation: { label: "专家委派", shortLabel: "委派", className: "cat-delegation" },
  noise: { label: "无效会话", shortLabel: "无效", className: "cat-noise" },
};

const DEFAULT_SUBSTANTIVE_KEYS = ["coding", "debug", "research", "ops"];
const DYNAMIC_CHIP_PALETTE = ["cat-coding", "cat-ops", "cat-research", "cat-debug"] as const;

export function isStructuralCategory(cat: string): boolean {
  return cat === "delegation" || cat === "noise";
}

function resolveDynamicCategoryClass(cat: string): string {
  if (/排障|故障|报错|值班|bug|修复|告警|异常/i.test(cat)) return "cat-debug";
  if (/数据|运维|清洗|部署|脚本|配置|工具|调度|sql|spark|airflow/i.test(cat)) return "cat-ops";
  if (/调研|架构|评审|审计|方案|文档|设计|review/i.test(cat)) return "cat-research";
  if (/研发|开发|编码|前端|后端|ui|重构|实现|工程/i.test(cat)) return "cat-coding";
  let hash = 0;
  for (let i = 0; i < cat.length; i++) {
    hash = (hash * 31 + cat.charCodeAt(i)) >>> 0;
  }
  return DYNAMIC_CHIP_PALETTE[hash % DYNAMIC_CHIP_PALETTE.length];
}

export function getSessionCategoryMeta(cat?: string): CategoryMeta | null {
  const key = (cat ?? "").trim();
  if (!key) return null;
  if (key in BUILTIN_CATEGORY_META) {
    return BUILTIN_CATEGORY_META[key];
  }
  return {
    label: key,
    shortLabel: key,
    className: resolveDynamicCategoryClass(key),
  };
}

const compareTag = new Intl.Collator("zh-CN").compare;

// Facet counts include the other filters, so switching one never shows stale totals.
// Optional knownSubstantiveCategories anchors categoryTabs and availableCategories to the full
// workspace taxonomy so typing a search query or switching projects never drops/flashes tabs.
export function filterSessions(
  sessions: Session[],
  category: CategoryFilterKey,
  tag: string,
  hideNoise: boolean,
  selectedId: string,
  knownSubstantiveCategories?: string[]
) {
  const counts: Record<string, number> = {
    all: 0,
    coding: 0,
    debug: 0,
    research: 0,
    ops: 0,
    delegation: 0,
    noise: 0,
    archived: 0,
  };
  const globalCategoryTotals = new Map<string, number>();
  const tags = new Map<string, number>();
  const pinned: Session[] = [];
  const recent: Session[] = [];
  const noiseSessionIds: string[] = [];
  let hiddenCount = 0;

  for (const s of sessions) {
    const archived = s.status === "archived";
    const cat = (s.category ?? "").trim();
    const noisy = cat === "noise" || cat === "delegation";
    const hideable = noisy && !s.pinned && s.id !== selectedId;
    const inAll = !archived && !(hideNoise && hideable);
    const inCategory =
      category === "all"
        ? inAll
        : category === "archived"
        ? archived
        : !archived && cat === category;

    if (!archived && cat && !isStructuralCategory(cat)) {
      globalCategoryTotals.set(cat, (globalCategoryTotals.get(cat) ?? 0) + 1);
    }

    if (inCategory) {
      for (const name of s.tags ?? []) tags.set(name, (tags.get(name) ?? 0) + 1);
    }
    if (tag && !s.tags?.includes(tag)) continue;
    if (archived) {
      counts.archived++;
    } else {
      if (cat) counts[cat] = (counts[cat] ?? 0) + 1;
      if (inAll) counts.all++;
      if (hideable) hiddenCount++;
      if (cat === "noise" && !s.pinned && s.status !== "running") {
        noiseSessionIds.push(s.id);
      }
    }
    if (inCategory) (s.pinned ? pinned : recent).push(s);
  }

  // Build dynamic substantive category list anchored to workspace taxonomy when provided.
  const discoveredSubstantive = Array.from(globalCategoryTotals.keys()).sort((a, b) => {
    const diff = (globalCategoryTotals.get(b) ?? 0) - (globalCategoryTotals.get(a) ?? 0);
    if (diff !== 0) return diff;
    const la = getSessionCategoryMeta(a)?.shortLabel ?? a;
    const lb = getSessionCategoryMeta(b)?.shortLabel ?? b;
    return compareTag(la, lb);
  });
  let substantiveKeys: string[];
  if (knownSubstantiveCategories && knownSubstantiveCategories.length > 0) {
    const seen = new Set<string>();
    substantiveKeys = [];
    for (const key of knownSubstantiveCategories) {
      const clean = key.trim();
      if (!clean || isStructuralCategory(clean) || seen.has(clean)) continue;
      seen.add(clean);
      substantiveKeys.push(clean);
    }
    for (const key of discoveredSubstantive) {
      if (!seen.has(key)) {
        seen.add(key);
        substantiveKeys.push(key);
      }
    }
  } else {
    substantiveKeys =
      discoveredSubstantive.length > 0 ? discoveredSubstantive : DEFAULT_SUBSTANTIVE_KEYS;
  }

  const categoryTabs: CategoryTabOption[] = [
    { key: "all", label: "全部", count: counts.all },
  ];
  for (const key of substantiveKeys) {
    const meta = getSessionCategoryMeta(key);
    categoryTabs.push({
      key,
      label: meta?.shortLabel ?? key,
      count: counts[key] ?? 0,
    });
  }
  if (
    category !== "all" &&
    category !== "archived" &&
    !isStructuralCategory(category) &&
    !substantiveKeys.includes(category)
  ) {
    const meta = getSessionCategoryMeta(category);
    categoryTabs.push({
      key: category,
      label: meta?.shortLabel ?? category,
      count: counts[category] ?? 0,
    });
  }
  categoryTabs.push(
    { key: "delegation", label: "委派", count: counts.delegation ?? 0 },
    { key: "noise", label: "无效", count: counts.noise ?? 0, isNoise: true },
    { key: "archived", label: "归档", count: counts.archived ?? 0 }
  );

  const availableCategories = [...substantiveKeys, "delegation", "noise"];

  return {
    categoryCounts: counts,
    categoryTabs,
    availableCategories,
    hiddenByHygieneCount: hiddenCount,
    noiseSessionIds,
    filteredSessions: pinned.concat(recent),
    tagOptions: Array.from(tags, ([value, badge]) => ({ value, label: value, badge }))
      .sort((a, b) => b.badge - a.badge || compareTag(a.label, b.label)),
  };
}
