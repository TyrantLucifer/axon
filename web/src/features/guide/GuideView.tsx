import { useEffect, useMemo, useState } from "react";
import {
  ArrowRight,
  BookOpen,
  Check,
  Copy,
  HelpCircle,
  Lock,
  MessageSquare,
  Search,
  ShieldCheck,
  Sparkles,
  Terminal,
  Zap,
} from "lucide-react";
import { apiFetch } from "../../api/client";
import type { SettingsSection } from "../../stores/uiStore";
import type { CustomCommandManifest } from "../../types";
import { copyText } from "../../utils/clipboard";

interface GuideViewProps {
  onOpenSettings: (section?: SettingsSection) => void;
}

interface ScenarioRow {
  id: string;
  scene: string;
  firstTrigger: string;
  followupRule: string;
  identity: string;
  latency: string;
  keywords: string;
}

interface CommandItem {
  cmd: string;
  example: string;
  summary: string;
  detail: string;
  badge: string;
  tone?: "ok" | "warn" | "neutral";
  keywords: string;
}

interface CommandGroup {
  id: string;
  title: string;
  desc: string;
  items: CommandItem[];
}

interface FaqItem {
  q: string;
  a: string;
  keywords: string;
}

const SCENARIO_ROWS: ScenarioRow[] = [
  {
    id: "dm-workspace",
    scene: "飞书私聊 / 个人话题工作台群",
    firstTrigger: "直接发消息，或发 /menu 打开控制台卡片",
    followupRule: "直接发消息（无需 /a），一话题一会话",
    identity: "Bot 交互卡片（含完整控制按钮）",
    latency: "~0.1s（Bot WS）",
    keywords: "私聊 工作台 dm workspace menu 直接聊",
  },
  {
    id: "coworker-no-bot",
    scene: "同事群 · 无 Bot",
    firstTrigger: "/a <内容>（由官方个人 OAuth 全局搜索捕捉）",
    followupRule: "下一句继续带 /a <内容>（自动复用同一会话，防跟同事说话误触）",
    identity: "私密回执到你的私聊 / 工作台",
    latency: "~30s（官方全局搜索）",
    keywords: "同事群 无机器人 无bot /a 官方搜索 续聊",
  },
  {
    id: "coworker-bot-owner-topic",
    scene: "同事群 · 有 Bot · 你顶层 /a 新起话题",
    firstTrigger: "顶层发 /a <内容>",
    followupRule: "直接回复（免 /a）或发 /a <内容>",
    identity: "Bot 无按钮隐私卡片回原话题",
    latency: "~0.1s（Bot WS）",
    keywords: "同事群 有bot 顶层 新起话题 续聊 免/a",
  },
  {
    id: "coworker-bot-thread",
    scene: "同事群 · 有 Bot · 你在同事话题里插话",
    firstTrigger: "话题内发 /a <内容> 或 @Axon <内容>",
    followupRule: "@Axon <内容>、引用 Axon 卡片或发 /a <内容>（自动复用会话）",
    identity: "Bot 无按钮隐私卡片回原话题",
    latency: "~0.1s（Bot WS）",
    keywords: "同事群 有bot @Axon 引用卡片 续聊",
  },
  {
    id: "super-private",
    scene: "任意群 · 私密联系中央主脑",
    firstTrigger: "/super <内容>、/a? <内容> 或 /a @super <内容>",
    followupRule: "继续发 /super 或 /a?，或在私聊主脑会话里直接聊",
    identity: "仅回你私聊 / 工作台（永不回同事群）",
    latency: "有 Bot ~0.1s；无 Bot 官方搜索 ~30s",
    keywords: "super 主脑 /a? 私密 跨群 永不回群",
  },
];

const GROUP_COMMANDS: CommandItem[] = [
  {
    cmd: "/a <内容>",
    example: "/a 总结一下这个话题的结论和下一步",
    summary: "携带群上下文触发助手回复",
    detail: "任意群通用：有 Bot 群 0.1s 输出无按钮隐私 Bot 卡片；无 Bot 群通过个人 OAuth 搜索捕捉并私密回执至你的私聊/工作台。",
    badge: "上下文回复",
    tone: "ok",
    keywords: "/a 话题 回复 上下文 引用",
  },
  {
    cmd: "/a @<专家/引擎> <内容>",
    example: "/a @codex 排查下上面这段报错日志",
    summary: "指定引擎或专家预设处理",
    detail: "支持指定托管引擎（@claude / @codex / @gemini / @agy / @dsh / @pi）或专家预设（如 @rsi / @mr-reviewer）。",
    badge: "指定专家",
    tone: "neutral",
    keywords: "/a @claude @codex @gemini @agy @deepseek @dsh @pi @rsi 专家 引擎",
  },
  {
    cmd: "/a <自定义指令名> [内容]",
    example: "/a summary",
    summary: "在同事群直接触发自定义指令",
    detail: "按指令中心配置的 delivery 策略投递（支持仅私密、先确认后发群或 Bot 隐私卡片）。",
    badge: "自定义指令",
    tone: "neutral",
    keywords: "/a 自定义指令 custom delivery",
  },
  {
    cmd: "/a todo <内容>",
    example: "/a todo 周五前把回归测试与发布验证结论同步给团队",
    summary: "快捷记录个人待办（私密不刷群）",
    detail: "自动提取上下文写入你的个人待办清单，默认私密回执，不往同事群刷屏。",
    badge: "私密待办",
    tone: "ok",
    keywords: "/a todo 待办 私密",
  },
  {
    cmd: "/a? <内容>  /  /super <内容>",
    example: "/a? 帮我私下查下这个报错，不要在群里说话",
    summary: "私密直达中央主脑（Axon Core）",
    detail: "支持 /super、/a?、/a @super 三种写法；跨群统筹、派子智能体排查专用，绝不往同事群发消息。",
    badge: "永不回群",
    tone: "warn",
    keywords: "/super /a? @super 主脑 私密 永不回群",
  },
  {
    cmd: "@Axon <内容>",
    example: "@Axon 帮大家整理下这份方案的风险点",
    summary: "有 Bot 群 0.1s 无按钮隐私 Bot 卡片",
    detail: "固定以 Bot 身份输出公开流式卡片，自动隐藏所有个人控制台按钮，保护隐私。",
    badge: "Bot 卡片",
    tone: "neutral",
    keywords: "@Axon bot 卡片 隐私 无按钮",
  },
  {
    cmd: "/a --private / --confirm / --as-bot",
    example: "/a --confirm 帮我草拟一段回复",
    summary: "单次覆盖投递策略修饰符",
    detail: "--private 强制仅回私聊；--confirm 先发私聊审批卡确认后再由 Bot 投递到原话题；--as-bot 显式走无按钮 Bot 卡片。",
    badge: "修饰参数",
    tone: "neutral",
    keywords: "--private --confirm --as-bot 修饰 审批",
  },
];

const DM_COMMAND_GROUPS: CommandGroup[] = [
  {
    id: "session-ctrl",
    title: "控制台与会话管理",
    desc: "在飞书私聊或个人话题工作台群直接发送，管理当前会话生命周期。",
    items: [
      {
        cmd: "/menu",
        example: "/menu",
        summary: "弹出统一控制台卡片（同 /help）",
        detail: "一键切会话、新建会话、切引擎、查看待办与定时任务，无需记一堆零散别名。",
        badge: "高频",
        tone: "ok",
        keywords: "/menu /help 菜单 控制台",
      },
      {
        cmd: "/new [标题]",
        example: "/new 排查线上服务超时",
        summary: "新建独立会话",
        detail: "创建新的规范会话并绑定到当前私聊或工作台话题。",
        badge: "会话",
        keywords: "/new 新建 会话",
      },
      {
        cmd: "/fork [标题]",
        example: "/fork 尝试方案 B",
        summary: "从当前会话分叉新会话",
        detail: "保留历史上下文并拆出独立分支探索不同方案。",
        badge: "会话",
        keywords: "/fork 分叉 会话",
      },
      {
        cmd: "/stop",
        example: "/stop",
        summary: "立即中止当前回合",
        detail: "向当前正在运行的 Worker 发送取消信号，安全停止生成或工具执行。",
        badge: "控制",
        tone: "warn",
        keywords: "/stop 停止 取消",
      },
      {
        cmd: "/status",
        example: "/status",
        summary: "查看当前会话状态",
        detail: "展示会话 ID、引擎/模型、运行状态与最近上下文摘要。",
        badge: "状态",
        keywords: "/status 状态 当前会话",
      },
      {
        cmd: "/bind",
        example: "/bind",
        summary: "绑定或切换会话",
        detail: "将当前飞书对话重新绑定到指定已有会话。",
        badge: "会话",
        keywords: "/bind 绑定 切换",
      },
    ],
  },
  {
    id: "engine-efficiency",
    title: "引擎、待办、记忆与受控外发",
    desc: "切换推理引擎、沉淀个人资产，或通过外发审批网关代发消息。",
    items: [
      {
        cmd: "/engine",
        example: "/engine",
        summary: "切换引擎、模型与思考档位",
        detail: "弹出交互卡片，支持一键切换 claude / codex / gemini / agy / dsh / pi 及思考强度。",
        badge: "高频",
        tone: "ok",
        keywords: "/engine 引擎 模型 思考",
      },
      {
        cmd: "/todo [内容]",
        example: "/todo 明早跟进灰度升级状态",
        summary: "管理个人待办清单",
        detail: "无参数查看未完成待办，带文本快速创建并支持飞书提醒。",
        badge: "效率",
        keywords: "/todo 待办 清单",
      },
      {
        cmd: "/memo [内容]",
        example: "/memo 记录：数据库连接池超时需优先排查连接泄漏与慢查询",
        summary: "沉淀到 OneMemory 长期记忆",
        detail: "自动按合规分区（corp / general）归档，供后续所有 Agent 会话共享检索。",
        badge: "记忆",
        keywords: "/memo 记忆 vault onememory",
      },
      {
        cmd: "/send <目标> <内容>",
        example: "/send",
        summary: "受控外发网关发消息",
        detail: "经审计与高危审批卡保护通过官方 Bot 向飞书群或同事发送消息。",
        badge: "外发",
        tone: "warn",
        keywords: "/send 外发 发消息 审批",
      },
    ],
  },
  {
    id: "orchestration-ops",
    title: "中枢编排、研发与巡检",
    desc: "跨会话统筹、后台委派、代码 diff、定时任务与话题工作台管理。",
    items: [
      {
        cmd: "/super [内容]",
        example: "/super 汇总今天未闭环的 P0/P1 告警",
        summary: "直达中央主脑（Axon Core）",
        detail: "全局统筹多任务、多会话与多引擎委派的唯一主脑入口。",
        badge: "主脑",
        tone: "ok",
        keywords: "/super 主脑 统筹",
      },
      {
        cmd: "/agents",
        example: "/agents",
        summary: "查看与启动专家预设",
        detail: "列出所有已配置的专家角色（如 RSI 工程师、MR 审查官、值班排障员）。",
        badge: "专家",
        keywords: "/agents 专家 预设",
      },
      {
        cmd: "/delegate <任务>",
        example: "/delegate 只读排查最近一次构建失败日志原因",
        summary: "后台委派子智能体",
        detail: "派生隔离上下文子会话异步执行并在完成后汇报结论。",
        badge: "委派",
        keywords: "/delegate 委派 子智能体",
      },
      {
        cmd: "/tasks",
        example: "/tasks",
        summary: "全局运行中任务看板",
        detail: "查看所有活跃会话与后台任务进度；在同事群触发时自动转私聊防泄露。",
        badge: "看板",
        keywords: "/tasks 任务 看板",
      },
      {
        cmd: "/diff",
        example: "/diff",
        summary: "查看当前会话代码变更摘要",
        detail: "直接返回 git diff 统计，手机端快速核查改动范围。",
        badge: "研发",
        keywords: "/diff 代码 变更 git",
      },
      {
        cmd: "/cron [run|pause|resume <id>]",
        example: "/cron",
        summary: "管理定时巡检任务",
        detail: "查看定时任务卡片，或立即运行、暂停、恢复指定定时任务。",
        badge: "定时",
        keywords: "/cron 定时 巡检",
      },
      {
        cmd: "/workspace [bind|unbind]",
        example: "/workspace",
        summary: "管理飞书并发话题群工作台",
        detail: "创建或绑定飞书话题群，实现“一个话题一个独立 Agent 会话”。",
        badge: "工作台",
        keywords: "/workspace bind 话题群 工作台",
      },
      {
        cmd: "/history [关键词]",
        example: "/history axon",
        summary: "检索并认领外部 CLI 历史会话",
        detail: "索引本机 Codex / Claude / Gemini / Pi 存量会话并一键认领进 Axon。",
        badge: "历史",
        keywords: "/history 历史 认领 cli",
      },
      {
        cmd: "/case",
        example: "/case",
        summary: "查看与追踪跨会话案件（Case）",
        detail: "按事件/需求维度串联多个相关会话、告警与决策进展。",
        badge: "案件",
        keywords: "/case 案件 追踪",
      },
    ],
  },
];

const DELIVERY_MODES: Array<{
  mode: string;
  label: string;
  desc: string;
  tone: "ok" | "warn" | "neutral";
}> = [
  {
    mode: "private",
    label: "仅自己可见",
    desc: "默认最安全：结果只发到你的私聊 / 工作台，绝不发进同事群（todo/memo 类指令强制归入此模式）。",
    tone: "ok",
  },
  {
    mode: "thread_confirm",
    label: "私聊确认后回话题",
    desc: "生成后先在私聊弹审批确认卡，你点击同意后再由 Bot 回复到原话题。",
    tone: "warn",
  },
  {
    mode: "thread_auto",
    label: "直接回原话题",
    desc: "跳过确认卡，直接由 Bot 在目标消息下创建或续写话题回复。",
    tone: "neutral",
  },
  {
    mode: "bot_card",
    label: "Bot 隐私卡片回话题",
    desc: "在已拉机器人的群里以无按钮隐私流式卡片回复原话题。",
    tone: "neutral",
  },
];

const FAQ_ITEMS: FaqItem[] = [
  {
    q: "同事在群里发 /a、@Axon 或 /super，会触发我的 Axon 吗？",
    a: "绝对不会。Bot WebSocket 与官方全局搜索（from_ids 锁定本人）两条链路全部执行 fail-closed 的 Owner 强校验，任何非本人账号发出的消息一律静默忽略。",
    keywords: "同事 触发 权限 安全 owner 校验 冒充",
  },
  {
    q: "在无机器人群通过 /a 触发并收到回执后，下一句续聊还要加 /a 吗？",
    a: "需要。在无机器人同事群里要求续聊继续带 /a 是为了防止你顺手和同事正常聊天时误触。同一话题下再发 /a 会自动复用刚才的会话并增量拉取新消息，不会重开新会话。",
    keywords: "续聊 下一句 /a 复用 会话 误触",
  },
  {
    q: "为什么我发了 /a 测试 后，Web 左侧会话栏一开始没看到这个新会话？",
    a: "因为消息内容只有“测试”，回合结束后自动分类器按规则把无实质内容的短测试打上了 noise（无效会话）标签，并被左侧栏默认折叠进了「无效」Tab。发送真实业务问题就不会被归入无效会话。",
    keywords: "无效会话 noise 折叠 侧边栏 测试 看不到",
  },
  {
    q: "在同事群里 @Axon 弹出来的卡片，同事能看到我的私人按钮吗？",
    a: "不会。同事群里的 @Axon 固定走 --as-bot 无按钮隐私流式卡片（buildPublicTurnCard），自动隐藏所有控制台、切引擎、查看工作区等私人操作按钮。",
    keywords: "@Axon 卡片 按钮 隐私 同事群",
  },
];

const DELIVERY_LABELS: Record<string, string> = {
  private: "仅私聊/工作台",
  thread_confirm: "确认后回话题",
  thread_auto: "直发回话题",
  bot_card: "Bot 隐私卡片",
};

export function GuideView({ onOpenSettings }: GuideViewProps) {
  const [query, setQuery] = useState("");
  const [copiedKey, setCopiedKey] = useState("");
  const [customCmds, setCustomCmds] = useState<CustomCommandManifest[]>([]);

  useEffect(() => {
    let alive = true;
    void (async () => {
      try {
        const cRes = await apiFetch<{ commands?: CustomCommandManifest[] }>(
          "/api/v1/commands/custom"
        ).catch(() => ({
          commands: [],
        }));
        if (!alive) return;
        setCustomCmds(cRes?.commands ?? []);
      } catch {
        // ignore transient errors; static guide stays fully readable
      }
    })();
    return () => {
      alive = false;
    };
  }, []);

  const handleCopy = (key: string, text: string) => {
    void copyText(text);
    setCopiedKey(key);
    window.setTimeout(() => setCopiedKey((cur) => (cur === key ? "" : cur)), 1600);
  };

  const q = query.trim().toLowerCase();
  const matchText = (...fields: string[]) => {
    if (!q) return true;
    return fields.join(" ").toLowerCase().includes(q);
  };

  const filteredScenarios = useMemo(
    () =>
      SCENARIO_ROWS.filter((r) =>
        matchText(r.scene, r.firstTrigger, r.followupRule, r.identity, r.latency, r.keywords)
      ),
    [q]
  );

  const filteredGroupCmds = useMemo(
    () =>
      GROUP_COMMANDS.filter((c) =>
        matchText(c.cmd, c.example, c.summary, c.detail, c.badge, c.keywords)
      ),
    [q]
  );

  const filteredDMGroups = useMemo(
    () =>
      DM_COMMAND_GROUPS.map((g) => ({
        ...g,
        items: g.items.filter((c) =>
          matchText(g.title, c.cmd, c.example, c.summary, c.detail, c.badge, c.keywords)
        ),
      })).filter((g) => g.items.length > 0),
    [q]
  );

  const filteredCustomCmds = useMemo(
    () =>
      customCmds.filter((c) =>
        matchText(
          c.name,
          c.summary || "",
          (c.aliases || []).join(" "),
          c.delivery || "",
          c.target || ""
        )
      ),
    [customCmds, q]
  );

  const filteredFaqs = useMemo(
    () => FAQ_ITEMS.filter((f) => matchText(f.q, f.a, f.keywords)),
    [q]
  );

  const nothingMatched =
    q !== "" &&
    filteredScenarios.length === 0 &&
    filteredGroupCmds.length === 0 &&
    filteredDMGroups.length === 0 &&
    filteredCustomCmds.length === 0 &&
    filteredFaqs.length === 0;

  return (
    <div className="ax-page" style={{ overflowY: "auto" }}>
      <div
        style={{
          width: "100%",
          maxWidth: 1080,
          margin: "0 auto",
          padding: "24px 20px 56px",
          display: "flex",
          flexDirection: "column",
          gap: 18,
        }}
      >
        {/* Header */}
        <header
          style={{
            display: "flex",
            flexWrap: "wrap",
            alignItems: "flex-start",
            justifyContent: "space-between",
            gap: 14,
          }}
        >
          <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
              <BookOpen size={20} style={{ color: "var(--accent)" }} />
              <h1 className="ax-page-title" style={{ margin: 0 }}>
                Axon 使用指南与飞书指令速查
              </h1>
            </div>
            <p className="ax-page-subtitle" style={{ margin: 0 }}>
              一页看清同事群 / 私聊 / 工作台触发规则、续聊复用逻辑、安全边界与全部支持命令（点击示例可直接复制）。
            </p>
          </div>

          <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 8 }}>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              onClick={() => onOpenSettings("feishu")}
            >
              <Zap size={13} />
              <span>飞书集成配置</span>
              <ArrowRight size={12} />
            </button>
            <button
              type="button"
              className="ax-btn ax-btn-sm"
              onClick={() => onOpenSettings("extensions")}
            >
              <Sparkles size={13} />
              <span>管理自定义指令</span>
              <ArrowRight size={12} />
            </button>
          </div>
        </header>

        {/* Live Status + Search Bar */}
        <div
          className="ax-card"
          style={{
            display: "flex",
            flexWrap: "wrap",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 12,
            padding: "12px 14px",
          }}
        >
          <div
            style={{
              position: "relative",
              flex: "1 1 280px",
              minWidth: 220,
              display: "flex",
              alignItems: "center",
            }}
          >
            <Search
              size={14}
              style={{
                position: "absolute",
                left: 11,
                color: "var(--muted)",
                pointerEvents: "none",
              }}
            />
            <input
              type="text"
              className="input"
              style={{ width: "100%", paddingLeft: 32 }}
              placeholder="快速筛选场景、指令或问题（如：/a、/super、续聊、同事、todo）..."
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
          </div>
        </div>

        {/* Security Redline Banner */}
        <section
          className="ax-card"
          style={{
            borderColor: "var(--emerald-soft)",
            background: "var(--surface-elev)",
            display: "flex",
            flexDirection: "column",
            gap: 8,
          }}
        >
          <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, fontSize: 14 }}>
            <ShieldCheck size={16} style={{ color: "var(--emerald)" }} />
            <span>核心安全红线：同事发任何指令都绝对不会触发</span>
          </div>
          <div
            style={{
              display: "grid",
              gridTemplateColumns: "repeat(auto-fit, minmax(240px, 1fr))",
              gap: 10,
              fontSize: 12.5,
              color: "var(--text-secondary)",
              lineHeight: 1.55,
            }}
          >
            <div>
              <strong style={{ color: "var(--text)" }}>1. 双路 Owner 强校验：</strong>
              Bot 长连接与官方全局搜索均执行 fail-closed 本人身份校验，同事发 <code>/a</code>、<code>@Axon</code>、<code>/super</code> 或引用卡片 100% 静默忽略。
            </div>
            <div>
              <strong style={{ color: "var(--text)" }}>2. 同事群身份不串线：</strong>
              <code>@Axon</code> 与 <code>/a</code> 均通过无按钮隐私 Bot 卡片或私密回执响应；<code>/super</code> 与 <code>/a?</code> 永远只回你的私聊/工作台。
            </div>
            <div>
              <strong style={{ color: "var(--text)" }}>3. 同话题自动续接：</strong>
              在同一个话题内继续触发，会自动复用已绑定的原会话并增量拉取新消息，不会重开一堆碎片会话。
            </div>
          </div>
        </section>

        {nothingMatched && (
          <div className="ax-card" style={{ textAlign: "center", padding: "28px 16px", color: "var(--muted)" }}>
            未找到匹配「{query}」的指南内容，试试清空关键词或搜索 <code>/a</code>、<code>/super</code>、<code>续聊</code>。
          </div>
        )}

        {/* Section 1: Scenario & Follow-up Matrix */}
        {filteredScenarios.length > 0 && (
          <section className="ax-card" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
              <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, fontSize: 15 }}>
                <MessageSquare size={16} style={{ color: "var(--accent)" }} />
                <span>一、全场景触发与续聊规则速查</span>
              </div>
              <span style={{ fontSize: 12, color: "var(--muted)" }}>
                所有场景均仅响应本人账号
              </span>
            </div>

            <div style={{ overflowX: "auto" }}>
              <table
                style={{
                  width: "100%",
                  borderCollapse: "collapse",
                  fontSize: 12.5,
                  lineHeight: 1.55,
                  minWidth: 680,
                }}
              >
                <thead>
                  <tr style={{ borderBottom: "1px solid var(--border)", textAlign: "left", color: "var(--muted)" }}>
                    <th style={{ padding: "8px 10px", fontWeight: 600 }}>所在场景</th>
                    <th style={{ padding: "8px 10px", fontWeight: 600 }}>首次怎么触发</th>
                    <th style={{ padding: "8px 10px", fontWeight: 600 }}>续聊怎么发（下一句）</th>
                    <th style={{ padding: "8px 10px", fontWeight: 600 }}>回复身份</th>
                    <th style={{ padding: "8px 10px", fontWeight: 600 }}>延迟与兜底</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredScenarios.map((row) => (
                    <tr key={row.id} style={{ borderBottom: "1px solid var(--border-subtle, var(--border))" }}>
                      <td style={{ padding: "10px", fontWeight: 600, color: "var(--text)", whiteSpace: "nowrap" }}>
                        {row.scene}
                      </td>
                      <td style={{ padding: "10px", color: "var(--text-secondary)" }}>{row.firstTrigger}</td>
                      <td style={{ padding: "10px", color: "var(--text)" }}>{row.followupRule}</td>
                      <td style={{ padding: "10px", color: "var(--text-secondary)" }}>{row.identity}</td>
                      <td style={{ padding: "10px", color: "var(--muted)" }}>{row.latency}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        )}

        {/* Section 2: Coworker Group Commands */}
        {filteredGroupCmds.length > 0 && (
          <section className="ax-card" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, fontSize: 15 }}>
              <Zap size={16} style={{ color: "var(--accent)" }} />
              <span>二、同事群高频指令速查（点击即可复制示例）</span>
            </div>

            <div
              style={{
                display: "grid",
                gridTemplateColumns: "repeat(auto-fit, minmax(300px, 1fr))",
                gap: 10,
              }}
            >
              {filteredGroupCmds.map((item) => {
                const key = `grp:${item.cmd}`;
                return (
                  <div
                    key={item.cmd}
                    style={{
                      border: "1px solid var(--border)",
                      borderRadius: 10,
                      padding: "12px 13px",
                      background: "var(--surface-elev)",
                      display: "flex",
                      flexDirection: "column",
                      gap: 6,
                    }}
                  >
                    <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                      <code style={{ fontSize: 13, fontWeight: 600, color: "var(--text)" }}>{item.cmd}</code>
                      <span
                        className={`status-tag ${
                          item.tone === "ok" ? "ok" : item.tone === "warn" ? "warn" : ""
                        }`}
                      >
                        {item.badge}
                      </span>
                    </div>
                    <div style={{ fontSize: 13, fontWeight: 500, color: "var(--text)" }}>{item.summary}</div>
                    <div style={{ fontSize: 12, color: "var(--text-secondary)", lineHeight: 1.5 }}>
                      {item.detail}
                    </div>
                    <div
                      style={{
                        marginTop: 4,
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "space-between",
                        gap: 8,
                        padding: "6px 8px",
                        borderRadius: 7,
                        background: "var(--surface)",
                        border: "1px solid var(--border)",
                      }}
                    >
                      <code
                        style={{
                          fontSize: 11.5,
                          color: "var(--text-secondary)",
                          overflow: "hidden",
                          textOverflow: "ellipsis",
                          whiteSpace: "nowrap",
                        }}
                      >
                        {item.example}
                      </code>
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={() => handleCopy(key, item.example)}
                        title="复制示例"
                      >
                        {copiedKey === key ? <Check size={12} /> : <Copy size={12} />}
                        <span>{copiedKey === key ? "已复制" : "复制"}</span>
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          </section>
        )}

        {/* Section 3: DM & Workspace Control Commands */}
        {filteredDMGroups.length > 0 && (
          <section className="ax-card" style={{ display: "flex", flexDirection: "column", gap: 16 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, fontSize: 15 }}>
              <Terminal size={16} style={{ color: "var(--accent)" }} />
              <span>三、飞书私聊 &amp; 话题工作台控制指令全览</span>
            </div>

            {filteredDMGroups.map((group) => (
              <div key={group.id} style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                <div>
                  <div style={{ fontSize: 13.5, fontWeight: 600, color: "var(--text)" }}>{group.title}</div>
                  <div style={{ fontSize: 12, color: "var(--muted)" }}>{group.desc}</div>
                </div>
                <div
                  style={{
                    display: "grid",
                    gridTemplateColumns: "repeat(auto-fit, minmax(270px, 1fr))",
                    gap: 8,
                  }}
                >
                  {group.items.map((item) => {
                    const key = `dm:${item.cmd}`;
                    return (
                      <div
                        key={item.cmd}
                        style={{
                          border: "1px solid var(--border)",
                          borderRadius: 9,
                          padding: "10px 12px",
                          background: "var(--surface-elev)",
                          display: "flex",
                          flexDirection: "column",
                          gap: 4,
                        }}
                      >
                        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 6 }}>
                          <code style={{ fontSize: 12.5, fontWeight: 600, color: "var(--text)" }}>{item.cmd}</code>
                          <button
                            type="button"
                            className="btn ghost xs"
                            onClick={() => handleCopy(key, item.example)}
                            title={`复制 ${item.example}`}
                          >
                            {copiedKey === key ? <Check size={11} /> : <Copy size={11} />}
                          </button>
                        </div>
                        <div style={{ fontSize: 12.5, fontWeight: 500, color: "var(--text)" }}>{item.summary}</div>
                        <div style={{ fontSize: 11.5, color: "var(--text-secondary)", lineHeight: 1.45 }}>
                          {item.detail}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            ))}
          </section>
        )}

        {/* Section 4: Custom Commands & Delivery Modes */}
        {(!q || filteredCustomCmds.length > 0 || matchText("delivery private thread_confirm thread_auto bot_card 自定义指令")) && (
          <section className="ax-card" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
              <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, fontSize: 15 }}>
                <Lock size={16} style={{ color: "var(--accent)" }} />
                <span>四、自定义指令与 delivery 投递策略</span>
              </div>
              <button
                type="button"
                className="ax-btn ax-btn-sm"
                onClick={() => onOpenSettings("extensions")}
              >
                <span>打开指令中心编辑</span>
                <ArrowRight size={12} />
              </button>
            </div>

            <div
              style={{
                display: "grid",
                gridTemplateColumns: "repeat(auto-fit, minmax(220px, 1fr))",
                gap: 8,
              }}
            >
              {DELIVERY_MODES.map((m) => (
                <div
                  key={m.mode}
                  style={{
                    border: "1px solid var(--border)",
                    borderRadius: 9,
                    padding: "10px 12px",
                    background: "var(--surface-elev)",
                    display: "flex",
                    flexDirection: "column",
                    gap: 4,
                  }}
                >
                  <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 6 }}>
                    <code style={{ fontSize: 12, fontWeight: 600 }}>{m.mode}</code>
                    <span className={`status-tag ${m.tone === "ok" ? "ok" : m.tone === "warn" ? "warn" : ""}`}>
                      {m.label}
                    </span>
                  </div>
                  <div style={{ fontSize: 12, color: "var(--text-secondary)", lineHeight: 1.45 }}>{m.desc}</div>
                </div>
              ))}
            </div>

            {filteredCustomCmds.length > 0 && (
              <div style={{ display: "flex", flexDirection: "column", gap: 8, marginTop: 4 }}>
                <div style={{ fontSize: 13, fontWeight: 600, color: "var(--text)" }}>
                  你当前已配置的自定义指令（{filteredCustomCmds.length} 个）
                </div>
                <div
                  style={{
                    display: "grid",
                    gridTemplateColumns: "repeat(auto-fit, minmax(260px, 1fr))",
                    gap: 8,
                  }}
                >
                  {filteredCustomCmds.map((c) => {
                    const trigger = `/a ${c.name}`;
                    const key = `custom:${c.name}`;
                    return (
                      <div
                        key={c.name}
                        style={{
                          border: "1px solid var(--border)",
                          borderRadius: 9,
                          padding: "9px 12px",
                          background: "var(--surface)",
                          display: "flex",
                          flexDirection: "column",
                          gap: 4,
                        }}
                      >
                        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 6 }}>
                          <code style={{ fontSize: 12.5, fontWeight: 600 }}>{trigger}</code>
                          <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                            <span className="status-tag">
                              {DELIVERY_LABELS[c.delivery || "private"] || c.delivery || "仅私聊/工作台"}
                            </span>
                            <button
                              type="button"
                              className="btn ghost xs"
                              onClick={() => handleCopy(key, trigger)}
                              title={`复制 ${trigger}`}
                            >
                              {copiedKey === key ? <Check size={11} /> : <Copy size={11} />}
                            </button>
                          </div>
                        </div>
                        <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>
                          {c.summary || "自定义 Prompt 指令"}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </section>
        )}

        {/* Section 5: FAQ */}
        {filteredFaqs.length > 0 && (
          <section className="ax-card" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 8, fontWeight: 600, fontSize: 15 }}>
              <HelpCircle size={16} style={{ color: "var(--accent)" }} />
              <span>五、常见问题 FAQ</span>
            </div>

            <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
              {filteredFaqs.map((item) => (
                <div
                  key={item.q}
                  style={{
                    border: "1px solid var(--border)",
                    borderRadius: 9,
                    padding: "11px 13px",
                    background: "var(--surface-elev)",
                    display: "flex",
                    flexDirection: "column",
                    gap: 5,
                  }}
                >
                  <div style={{ fontSize: 13, fontWeight: 600, color: "var(--text)" }}>Q：{item.q}</div>
                  <div style={{ fontSize: 12.5, color: "var(--text-secondary)", lineHeight: 1.55 }}>
                    A：{item.a}
                  </div>
                </div>
              ))}
            </div>
          </section>
        )}
      </div>
    </div>
  );
}
