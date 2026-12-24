/* ==========================================================================
   Axon 50s Cinematic Launch Film — Deterministic Timeline Engine
   Supports Interactive Web Playback (EN/ZH, 16:9/9:16, Web Audio SFX)
   AND Headless Frame-Exact Export via window.__PROMO__.seek(timeMs)
   ========================================================================== */

(() => {
  'use strict';

  const DURATION_MS = 50000;

  const SCENES = [
    { id: 'scene-1', start: 0,     end: 7000,  code: '01 / 06', name: { en: 'THE CHAOS',         zh: '碎片化困局' } },
    { id: 'scene-2', start: 7000,  end: 16000, code: '02 / 06', name: { en: '6 ENGINES',         zh: '六大引擎统一' } },
    { id: 'scene-3', start: 16000, end: 26000, code: '03 / 06', name: { en: 'MULTI-SURFACE',     zh: '跨端无缝接管' } },
    { id: 'scene-4', start: 26000, end: 35000, code: '04 / 06', name: { en: 'ONEMEMORY MCP',     zh: '委派与共享记忆' } },
    { id: 'scene-5', start: 35000, end: 43000, code: '05 / 06', name: { en: 'MESH & UPGRADE',    zh: '多机网格与热升级' } },
    { id: 'scene-6', start: 43000, end: 50000, code: '06 / 06', name: { en: 'LAUNCH AXON',       zh: '一行命令启程' } },
  ];

  const TEXT = {
    en: {
      'hud.tag': 'OPEN SOURCE CONTROL PLANE',
      's1.eyebrow': '01 · THE FRAGMENTATION PROBLEM',
      's1.title': 'Your AI Agents Are Scattered Everywhere.',
      's1.sub': 'Disconnected tabs, sleeping laptops, lost context, and broken workflows.',
      's1.alert0': '⚠ LAPTOP SLEPT · PROCESS KILLED',
      's1.alert1': '⚠ SSH DISCONNECTED',
      's1.alert2': '⚠ CONTEXT ISOLATED',
      's1.alert3': '⚠ UNREACHABLE ON MOBILE',

      's2.eyebrow': '02 · ONE GO MICROKERNEL',
      's2.title': '6 Leading Engines. One Canonical Session.',
      's2.sub': 'Unmodified official CLIs · Zero OAuth token scraping · Append-only JSONL durability.',
      's2.pill1': '✓ Unmodified Official CLIs',
      's2.pill2': '✓ Zero OAuth Token Scraping',
      's2.pill3': '✓ Native Session Resume',
      's2.pill4': '✓ Single Go Binary',

      's3.eyebrow': '03 · MULTI-SURFACE TAKEOVER & /switch',
      's3.title': 'Start on Phone. Attach in Terminal. Switch Mid-Flight.',
      's3.sub': 'Feishu / Lark, Web Console, and Terminal TUI mirror one live event stream.',
      's3.sync': 'LIVE 3-WAY SYNC',
      's3.surf1': 'Mobile Bot Card',
      's3.msg': 'Fix mutex race in store/sqlite.go and verify with -race tests.',
      's3.feishuStatus': 'Streaming patch from Claude Code...',
      's3.feishuDone': 'Switched to Codex · All 14 -race tests passed!',
      's3.btnAttach': 'Open Web',
      's3.btnSwitch': '/switch codex',
      's3.handoff': 'Structured Handoff Complete: Claude Code → Codex · 0 Context Lost',

      's4.eyebrow': '04 · SUPER AGENT & ONEMEMORY MCP',
      's4.title': 'Parallel Subagents. Shared, Zone-Isolated Memory.',
      's4.sub': 'Fan out specialized agents across engines while OneMemory /mcp keeps corp & general cleanly isolated.',
      's4.task': '"Audit PR #482 for concurrency races & verify A1–A6 architecture invariants"',
      's4.subL': 'Scanning 14 files · running race detector & contract tests',
      's4.subR': 'Verifying A1–A6 import boundaries across 18 Go packages',
      's4.consensus': 'Auto Fan-In Complete · Consensus Synthesized in 11.4s',
      's4.vaultRule': 'Warn-First Compliance Router · Zero Cross-Zone Leakage',
      's4.corpChip': 'Internal Workspace',
      's4.genChip': 'Personal Knowledge',

      's5.eyebrow': '05 · INFRASTRUCTURE GRADE RELIABILITY',
      's5.title': 'Multi-Node Mesh. Zero-Loss Self-Upgrade.',
      's5.sub': 'Link laptops, cloud devboxes, and GPU rigs over Yamux — upgrade live without dropping a single session.',
      's5.u1t': 'Drain Active Turns',
      's5.u1s': 'Graceful turn boundary · 0 prompts dropped',
      's5.u2t': 'Canary Health Probe',
      's5.u2s': 'Candidate binary boots & passes /healthz',
      's5.u3t': 'Atomic Binary Cutover',
      's5.u3s': 'Zero-downtime swap + WebSocket reconnect',
      's5.u4t': 'Automatic Rollback Guard',
      's5.u4s': 'Instant self-heal on any regression',

      's6.tagline': 'Your 24/7 Personal Super Agent Control Plane',
    },
    zh: {
      'hud.tag': '开源个人 SUPER AGENT 控制面',
      's1.eyebrow': '01 · 碎片化困局',
      's1.title': '你的 AI Agent，正散落在各处。',
      's1.sub': '终端窗口各自为战、合盖休眠断连、上下文割裂、手机端无法随时接管。',
      's1.alert0': '⚠ 笔记本合盖休眠 · 进程中断',
      's1.alert1': '⚠ SSH 连接超时断开',
      's1.alert2': '⚠ 跨引擎上下文完全割裂',
      's1.alert3': '⚠ 离开工位无法手机操控',

      's2.eyebrow': '02 · 单一 Go 微内核架构',
      's2.title': '一个微内核，统领 6 大顶尖编码引擎',
      's2.sub': '全链路调用官方原版 CLI · 绝不抓取 OAuth Token · 仅追加 JSONL 持久化。',
      's2.pill1': '✓ 官方原版 CLI 直连',
      's2.pill2': '✓ 零 OAuth 抓取防封号',
      's2.pill3': '✓ 原生会话断点续跑',
      's2.pill4': '✓ 单二进制开箱即用',

      's3.eyebrow': '03 · 跨端无缝接管 & /switch 切换',
      's3.title': '手机发起，终端秒接，中途切换不丢上下文',
      's3.sub': '飞书 / Lark、Web 控制台与终端 TUI 实时镜像同一份 CanonicalSession 事件流。',
      's3.sync': '三端毫秒级实时同步',
      's3.surf1': '飞书交互卡片',
      's3.msg': '修复 store/sqlite.go 并发锁竞争，并运行 -race 竞态测试验证。',
      's3.feishuStatus': '正在流式同步 Claude Code 补丁...',
      's3.feishuDone': '已切换至 Codex · 14 项 -race 测试全部通过！',
      's3.btnAttach': '打开 Web',
      's3.btnSwitch': '/switch codex',
      's3.handoff': '结构化上下文交接完成：Claude Code → Codex · 0 上下文丢失',

      's4.eyebrow': '04 · SUPER AGENT 委派 & ONEMEMORY MCP',
      's4.title': '多引擎并行委派，统一且隔离的长期记忆',
      's4.sub': '同时扇出多专项子智能体，OneMemory /mcp 以 corp | general 双域守住合规红线。',
      's4.task': '「并行审计 PR #482 并发锁竞态，并校验 A1–A6 架构边界不变量」',
      's4.subL': '深度扫描 14 个文件 · 自动运行竞态检测与契约测试',
      's4.subR': '校验 18 个 Go 包的 A1–A6 依赖隔离边界',
      's4.consensus': '自动汇聚完成 · 11.4 秒产出结构化共识结论',
      's4.vaultRule': '默认 Warn 提示合规路由 · 绝不跨区泄露上下文',
      's4.corpChip': '内部研发隔离区',
      's4.genChip': '个人通用知识库',

      's5.eyebrow': '05 · 生产级常驻基础设施',
      's5.title': '多机 Yamux 统一网格 · 零丢会话热升级',
      's5.sub': '一条命令串联本机、云端开发机与 GPU 算力节点；在线升级绝不打断活跃对话。',
      's5.u1t': '活跃轮次优雅排空',
      's5.u1s': '等待当前轮次自然收口 · 0 条指令丢失',
      's5.u2t': '新版本金丝雀探针',
      's5.u2s': '候选二进制预启动并通过 /healthz 体检',
      's5.u3t': '原子切换零停机',
      's5.u3s': '无缝切流 + WebSocket 自动无感重连',
      's5.u4t': '异常自动秒级回滚',
      's5.u4s': '任何指标异常立即回退至稳定版本',

      's6.tagline': '你的 24/7 云端个人 Super Agent 控制面',
    },
  };

  const UI_TEXT = {
    en: {
      back: 'Back to Axon',
      filmTitle: 'Axon Launch Film · 50s',
      sound: 'SFX',
      star: 'Star on GitHub',
      m1: '1. Chaos',
      m2: '2. 6 Engines',
      m3: '3. /switch',
      m4: '4. OneMemory',
      m5: '5. NodeMesh',
      m6: '6. Launch',
    },
    zh: {
      back: '返回 Axon 主页',
      filmTitle: 'Axon 开源宣传片 · 50s',
      sound: '音效',
      star: 'GitHub Star',
      m1: '1. 困局',
      m2: '2. 六引擎',
      m3: '3. 跨端切换',
      m4: '4. 记忆委派',
      m5: '5. 网格热升',
      m6: '6. 一键启程',
    },
  };

  // Query parameters for deterministic headless export or deep links
  const params = new URLSearchParams(window.location.search);
  const RENDER_MODE = params.get('render') === '1';

  const state = {
    lang: params.get('lang') === 'zh' ? 'zh' : 'en',
    ratio: params.get('ratio') === '9:16' ? '9:16' : '16:9',
    timeMs: 0,
    playing: !RENDER_MODE,
    soundEnabled: false,
    lastFrameTs: 0,
    lastSceneIdx: -1,
    audioCtx: null,
    firedCues: new Set(),
  };

  if (RENDER_MODE) {
    document.body.classList.add('render-mode');
  }

  // DOM References
  const stage = document.getElementById('stage');
  const stageFrame = document.getElementById('stage-frame');
  const viewportShell = document.getElementById('viewport-shell');
  const bgCanvas = document.getElementById('bg-canvas');
  const bgCtx = bgCanvas.getContext('2d');

  const hudChapter = document.getElementById('hud-chapter');
  const hudChapterName = document.getElementById('hud-chapter-name');
  const hudTime = document.getElementById('hud-time');
  const stageProgressFill = document.getElementById('stage-progress-fill');
  const scrubber = document.getElementById('scrubber');
  const dockTime = document.getElementById('dock-time');
  const btnPlay = document.getElementById('btn-play');
  const iconPlay = document.getElementById('icon-play');
  const iconPause = document.getElementById('icon-pause');
  const btnRestart = document.getElementById('btn-restart');
  const btnAudio = document.getElementById('btn-audio');
  const btnFullscreen = document.getElementById('btn-fullscreen');
  const backLink = document.getElementById('back-link');

  const sceneEls = SCENES.map((s) => document.getElementById(s.id));
  const markerBtns = Array.from(document.querySelectorAll('.marker-btn'));
  const langBtns = Array.from(document.querySelectorAll('[data-lang-btn]'));
  const ratioBtns = Array.from(document.querySelectorAll('[data-ratio-btn]'));

  // Math & Easing Helpers
  const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
  const lerp = (a, b, t) => a + (b - a) * t;
  const invLerp = (a, b, v) => clamp((v - a) / (b - a), 0, 1);
  const easeOutCubic = (t) => 1 - Math.pow(1 - clamp(t, 0, 1), 3);
  const easeInOutCubic = (t) => {
    const x = clamp(t, 0, 1);
    return x < 0.5 ? 4 * x * x * x : 1 - Math.pow(-2 * x + 2, 3) / 2;
  };
  const easeOutBack = (t) => {
    const c1 = 1.70158;
    const c3 = c1 + 1;
    const x = clamp(t, 0, 1);
    return 1 + c3 * Math.pow(x - 1, 3) + c1 * Math.pow(x - 1, 2);
  };

  function typeSlice(str, progress) {
    const n = Math.floor(clamp(progress, 0, 1) * str.length);
    return str.slice(0, n);
  }

  // Deterministic Seeded PRNG for Particle Field
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a |= 0;
      a = (a + 0x6d2b79f5) | 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  const rand = mulberry32(20260401);
  const PARTICLES = Array.from({ length: 68 }, () => ({
    x: rand(),
    y: rand(),
    vx: (rand() - 0.5) * 0.018,
    vy: (rand() - 0.5) * 0.018,
    r: 1.4 + rand() * 2.6,
    phase: rand() * Math.PI * 2,
    hue: rand() > 0.5 ? 0 : rand() > 0.5 ? 1 : 2,
  }));

  // =========================================================================
  // Responsive Stage Scaling & Aspect Ratio
  // =========================================================================

  function applyRatio(ratio) {
    state.ratio = ratio === '9:16' ? '9:16' : '16:9';
    stage.setAttribute('data-ratio', state.ratio);

    const w = state.ratio === '9:16' ? 1080 : 1920;
    const h = state.ratio === '9:16' ? 1920 : 1080;
    bgCanvas.width = w;
    bgCanvas.height = h;

    ratioBtns.forEach((b) => b.classList.toggle('active', b.dataset.ratioBtn === state.ratio));
    fitStageToViewport();
    rebuildScene2SVG();
    renderAt(state.timeMs);
  }

  function fitStageToViewport() {
    const logicalW = state.ratio === '9:16' ? 1080 : 1920;
    const logicalH = state.ratio === '9:16' ? 1920 : 1080;

    if (RENDER_MODE) {
      stageFrame.style.width = `${logicalW}px`;
      stageFrame.style.height = `${logicalH}px`;
      stage.style.transform = 'scale(1)';
      return;
    }

    const rect = viewportShell.getBoundingClientRect();
    const availW = Math.max(240, rect.width - 36);
    const availH = Math.max(200, rect.height - 28);
    const scale = Math.min(availW / logicalW, availH / logicalH);

    stageFrame.style.width = `${Math.floor(logicalW * scale)}px`;
    stageFrame.style.height = `${Math.floor(logicalH * scale)}px`;
    stage.style.transform = `scale(${scale})`;
  }

  function applyLang(lang) {
    state.lang = lang === 'zh' ? 'zh' : 'en';
    document.documentElement.lang = state.lang === 'zh' ? 'zh-CN' : 'en';

    const dict = TEXT[state.lang];
    document.querySelectorAll('[data-t]').forEach((el) => {
      const key = el.getAttribute('data-t');
      if (dict[key] !== undefined) el.textContent = dict[key];
    });

    const uiDict = UI_TEXT[state.lang];
    document.querySelectorAll('[data-ui]').forEach((el) => {
      const key = el.getAttribute('data-ui');
      if (uiDict[key] !== undefined) el.textContent = uiDict[key];
    });

    langBtns.forEach((b) => b.classList.toggle('active', b.dataset.langBtn === state.lang));
    if (backLink) {
      backLink.href = `index.html?lang=${state.lang}`;
    }
    renderAt(state.timeMs);
  }

  // =========================================================================
  // Scene 2 Dynamic Connector SVG (Adapts to 16:9 and 9:16)
  // =========================================================================

  let s2Connectors = [];

  function rebuildScene2SVG() {
    const svg = document.getElementById('s2-svg');
    if (!svg) return;
    const isPortrait = state.ratio === '9:16';

    if (!isPortrait) {
      svg.setAttribute('viewBox', '0 0 1600 560');
      s2Connectors = [
        { d: 'M468,144 C600,144 635,280 790,280', color: '#a78bfa' },
        { d: 'M468,280 C600,280 635,280 790,280', color: '#34d399' },
        { d: 'M468,416 C600,416 635,280 790,280', color: '#fbbf24' },
        { d: 'M1132,144 C1000,144 965,280 810,280', color: '#38bdf8' },
        { d: 'M1132,280 C1000,280 965,280 810,280', color: '#22d3ee' },
        { d: 'M1132,416 C1000,416 965,280 810,280', color: '#60a5fa' },
      ];
    } else {
      svg.setAttribute('viewBox', '0 0 980 1080');
      s2Connectors = [
        { d: 'M490,320 C490,420 490,440 490,540', color: '#a78bfa' },
        { d: 'M320,320 C320,420 460,440 490,540', color: '#34d399' },
        { d: 'M660,320 C660,420 520,440 490,540', color: '#fbbf24' },
        { d: 'M490,760 C490,660 490,640 490,540', color: '#38bdf8' },
        { d: 'M320,760 C320,660 460,640 490,540', color: '#22d3ee' },
        { d: 'M660,760 C660,660 520,640 490,540', color: '#60a5fa' },
      ];
    }

    svg.innerHTML = s2Connectors
      .map(
        (c, i) => `
          <path id="s2-line-${i}" d="${c.d}" fill="none" stroke="${c.color}" stroke-opacity="0.38" stroke-width="3" stroke-linecap="round"/>
          <circle id="s2-pkt-${i}" r="6.5" fill="${c.color}"/>
        `
      )
      .join('');
  }

  // =========================================================================
  // Deterministic Background Canvas Renderer
  // =========================================================================

  const SCENE_PALETTES = [
    ['rgba(251, 113, 133, 0.22)', 'rgba(251, 191, 36, 0.14)'], // S1 Chaos
    ['rgba(34, 211, 238, 0.24)', 'rgba(129, 140, 248, 0.22)'], // S2 Engines
    ['rgba(52, 211, 153, 0.20)', 'rgba(34, 211, 238, 0.20)'],  // S3 Multi-Surface
    ['rgba(129, 140, 248, 0.24)', 'rgba(56, 189, 248, 0.18)'], // S4 Delegation
    ['rgba(34, 211, 238, 0.22)', 'rgba(52, 211, 153, 0.20)'],  // S5 NodeMesh
    ['rgba(34, 211, 238, 0.28)', 'rgba(129, 140, 248, 0.26)'], // S6 Launch
  ];

  function drawBackground(timeMs, sceneIdx) {
    const w = bgCanvas.width;
    const h = bgCanvas.height;
    const tSec = timeMs / 1000;

    // Base Obsidian Fill
    bgCtx.fillStyle = '#060912';
    bgCtx.fillRect(0, 0, w, h);

    // Subtle Breathing Auroras
    const pal = SCENE_PALETTES[sceneIdx] || SCENE_PALETTES[0];
    const ax1 = w * (0.24 + 0.08 * Math.sin(tSec * 0.45));
    const ay1 = h * (0.24 + 0.06 * Math.cos(tSec * 0.35));
    const g1 = bgCtx.createRadialGradient(ax1, ay1, 20, ax1, ay1, Math.max(w, h) * 0.55);
    g1.addColorStop(0, pal[0]);
    g1.addColorStop(1, 'rgba(6, 9, 18, 0)');
    bgCtx.fillStyle = g1;
    bgCtx.fillRect(0, 0, w, h);

    const ax2 = w * (0.76 + 0.07 * Math.cos(tSec * 0.38));
    const ay2 = h * (0.74 + 0.06 * Math.sin(tSec * 0.42));
    const g2 = bgCtx.createRadialGradient(ax2, ay2, 20, ax2, ay2, Math.max(w, h) * 0.52);
    g2.addColorStop(0, pal[1]);
    g2.addColorStop(1, 'rgba(6, 9, 18, 0)');
    bgCtx.fillStyle = g2;
    bgCtx.fillRect(0, 0, w, h);

    // Subtle Moving Cyber Dot Grid
    const spacing = 48;
    const driftX = (tSec * 10) % spacing;
    const driftY = (tSec * 6) % spacing;
    bgCtx.fillStyle = 'rgba(148, 163, 184, 0.13)';
    for (let x = driftX; x < w; x += spacing) {
      for (let y = driftY; y < h; y += spacing) {
        bgCtx.fillRect(x, y, 2, 2);
      }
    }

    // Deterministic Neural Particles + Filaments
    const pts = PARTICLES.map((p) => {
      const px = (((p.x + p.vx * tSec) % 1) + 1) % 1;
      const py = (((p.y + p.vy * tSec) % 1) + 1) % 1;
      return {
        x: px * w,
        y: py * h,
        r: p.r,
        alpha: 0.25 + 0.35 * (0.5 + 0.5 * Math.sin(tSec * 1.4 + p.phase)),
        color: p.hue === 0 ? '34,211,238' : p.hue === 1 ? '129,140,248' : '52,211,153',
      };
    });

    const maxDist = Math.min(w, h) * 0.16;
    bgCtx.lineWidth = 1;
    for (let i = 0; i < pts.length; i++) {
      const a = pts[i];
      for (let j = i + 1; j < pts.length; j++) {
        const b = pts[j];
        const dx = a.x - b.x;
        const dy = a.y - b.y;
        const d2 = dx * dx + dy * dy;
        if (d2 < maxDist * maxDist) {
          const dist = Math.sqrt(d2);
          const alpha = (1 - dist / maxDist) * 0.16;
          bgCtx.strokeStyle = `rgba(34, 211, 238, ${alpha.toFixed(3)})`;
          bgCtx.beginPath();
          bgCtx.moveTo(a.x, a.y);
          bgCtx.lineTo(b.x, b.y);
          bgCtx.stroke();
        }
      }
    }

    for (const p of pts) {
      bgCtx.fillStyle = `rgba(${p.color}, ${p.alpha.toFixed(3)})`;
      bgCtx.beginPath();
      bgCtx.arc(p.x, p.y, p.r, 0, Math.PI * 2);
      bgCtx.fill();
    }
  }

  // =========================================================================
  // Per-Scene Deterministic Frame Renderers
  // =========================================================================

  function renderScene1(localMs) {
    const isPortrait = state.ratio === '9:16';
    const baseRots = [-3.2, 2.8, 2.2, -2.6];
    const implode = easeInOutCubic(invLerp(4700, 6100, localMs));
    const centers = isPortrait
      ? [
          { dx: 240, dy: 430 },
          { dx: -240, dy: 180 },
          { dx: 240, dy: -160 },
          { dx: -240, dy: -410 },
        ]
      : [
          { dx: 420, dy: 180 },
          { dx: -420, dy: 165 },
          { dx: 360, dy: -165 },
          { dx: -370, dy: -175 },
        ];

    for (let i = 0; i < 4; i++) {
      const card = document.getElementById(`chaos-${i}`);
      const alertEl = document.getElementById(`alert-${i}`);
      const enter = easeOutCubic(invLerp(i * 280, i * 280 + 750, localMs));
      const alertP = easeOutBack(invLerp(2350 + i * 320, 2850 + i * 320, localMs));

      const tx = lerp(0, centers[i].dx, implode);
      const ty = lerp((1 - enter) * 44, centers[i].dy, implode);
      const sc = lerp(lerp(0.9, 1, enter), 0.14, implode);
      const rot = lerp(baseRots[i], baseRots[i] * 3.5, implode);
      const op = enter * (1 - invLerp(5400, 6100, localMs));

      card.style.opacity = op.toFixed(3);
      card.style.transform = `translate3d(${tx.toFixed(1)}px, ${ty.toFixed(1)}px, 0) scale(${sc.toFixed(3)}) rotate(${rot.toFixed(2)}deg)`;

      alertEl.style.opacity = clamp(alertP, 0, 1).toFixed(3);
      alertEl.style.transform = `scale(${lerp(1.18, 1, clamp(alertP, 0, 1)).toFixed(3)})`;
    }

    // Header fades out as singularity blooms
    const header = document.querySelector('.s1-header');
    header.style.opacity = (1 - invLerp(4800, 5650, localMs)).toFixed(3);

    // Singularity Axon Core Bloom
    const sing = document.getElementById('s1-singularity');
    const shock = document.getElementById('s1-shockwave');
    const bloom = easeOutBack(invLerp(5350, 6500, localMs));
    sing.style.opacity = clamp(invLerp(5300, 5900, localMs), 0, 1).toFixed(3);
    sing.style.transform = `translate(-50%, -50%) scale(${lerp(0.15, 1.06, bloom).toFixed(3)})`;

    const shockP = easeOutCubic(invLerp(5450, 6900, localMs));
    shock.style.opacity = (shockP > 0 ? (1 - shockP) * 0.9 : 0).toFixed(3);
    shock.style.transform = `translate(-50%, -50%) scale(${lerp(0.3, 4.2, shockP).toFixed(3)})`;
  }

  function renderScene2(localMs) {
    const hub = document.getElementById('s2-hub');
    const outerRing = document.getElementById('hub-ring-outer');
    const innerRing = document.getElementById('hub-ring-inner');
    const hubEnter = easeOutBack(invLerp(0, 900, localMs));

    hub.style.opacity = clamp(invLerp(0, 600, localMs), 0, 1).toFixed(3);
    hub.style.transform = `scale(${lerp(0.5, 1, hubEnter).toFixed(3)})`;
    outerRing.style.transform = `rotate(${(localMs * 0.018).toFixed(1)}deg)`;
    innerRing.style.transform = `rotate(${(-localMs * 0.025).toFixed(1)}deg)`;

    for (let i = 0; i < 6; i++) {
      const node = document.getElementById(`eng-${i}`);
      const p = easeOutCubic(invLerp(450 + i * 260, 1250 + i * 260, localMs));
      const xShift = (i < 3 ? -36 : 36) * (1 - p);
      node.style.opacity = p.toFixed(3);
      node.style.transform = `translate3d(${xShift.toFixed(1)}px, 0, 0) scale(${lerp(0.94, 1, p).toFixed(3)})`;

      const pathEl = document.getElementById(`s2-line-${i}`);
      const pktEl = document.getElementById(`s2-pkt-${i}`);
      if (pathEl && pktEl) {
        const len = pathEl.getTotalLength();
        const drawP = easeOutCubic(invLerp(1000 + i * 220, 2100 + i * 220, localMs));
        pathEl.style.strokeDasharray = `${len}`;
        pathEl.style.strokeDashoffset = `${len * (1 - drawP)}`;

        const cycle = ((localMs / 1800) + i * 0.17) % 1;
        const pt = pathEl.getPointAtLength(cycle * len);
        pktEl.setAttribute('cx', pt.x.toFixed(1));
        pktEl.setAttribute('cy', pt.y.toFixed(1));
        pktEl.setAttribute('opacity', drawP > 0.85 ? '0.95' : '0');
      }
    }

    const strip = document.getElementById('s2-strip');
    const stripP = easeOutCubic(invLerp(3600, 4600, localMs));
    strip.style.opacity = stripP.toFixed(3);
    strip.style.transform = `translateY(${((1 - stripP) * 20).toFixed(1)}px)`;
  }

  function renderScene3(localMs) {
    const dict = TEXT[state.lang];
    const ribbon = document.getElementById('s3-ribbon');
    const enginePill = document.getElementById('s3-engine-pill');
    const feishuStatus = document.getElementById('s3-feishu-status');
    const webBadge = document.getElementById('s3-web-badge');
    const webTest = document.getElementById('s3-web-test');

    const ribP = easeOutCubic(invLerp(100, 800, localMs));
    ribbon.style.opacity = ribP.toFixed(3);
    ribbon.style.transform = `translateY(${((1 - ribP) * -14).toFixed(1)}px)`;

    // 3 Surface cards cascade in
    for (let i = 0; i < 3; i++) {
      const card = document.getElementById(`s3-card-${i}`);
      const enter = easeOutCubic(invLerp(450 + i * 550, 1250 + i * 550, localMs));
      card.style.opacity = enter.toFixed(3);
      card.style.transform = `translateY(${((1 - enter) * 32).toFixed(1)}px)`;
    }

    // Web diff lines reveal progressively
    const diffIds = ['diff-l1', 'diff-l2', 'diff-l3', 'diff-l4'];
    diffIds.forEach((id, idx) => {
      const el = document.getElementById(id);
      const p = easeOutCubic(invLerp(2000 + idx * 360, 2500 + idx * 360, localMs));
      el.style.opacity = p.toFixed(3);
    });

    // Terminal typing: axon attach sess_8f2a
    const cmd1 = 'axon attach sess_8f2a';
    const cmd1P = invLerp(3200, 4500, localMs);
    document.getElementById('s3-tui-cmd1').textContent = typeSlice(cmd1, cmd1P);
    document.getElementById('s3-cur1').style.opacity = cmd1P > 0 && cmd1P < 1 ? '1' : '0';

    document.getElementById('s3-tui-out1').style.opacity = easeOutCubic(invLerp(4600, 5100, localMs)).toFixed(3);

    // Terminal typing: /switch codex
    const cmd2Row = document.getElementById('s3-tui-cmd2-row');
    cmd2Row.style.opacity = localMs >= 5200 ? '1' : '0';
    const cmd2 = '/switch codex';
    const cmd2P = invLerp(5350, 6400, localMs);
    document.getElementById('s3-tui-cmd2').textContent = typeSlice(cmd2, cmd2P);
    document.getElementById('s3-cur2').style.opacity = cmd2P > 0 && cmd2P < 1 ? '1' : '0';

    const switched = localMs >= 6600;
    document.getElementById('s3-tui-handoff').style.opacity = easeOutCubic(invLerp(6550, 7100, localMs)).toFixed(3);
    document.getElementById('s3-tui-pass').style.opacity = easeOutCubic(invLerp(7500, 8100, localMs)).toFixed(3);

    // Live sync state across all 3 surfaces once /switch fires
    enginePill.textContent = switched ? 'ENGINE: CODEX (HANDOFF)' : 'ENGINE: CLAUDE CODE';
    enginePill.classList.toggle('switched', switched);

    webBadge.textContent = switched ? 'codex · verified' : 'claude · streaming';
    webTest.style.opacity = easeOutCubic(invLerp(7600, 8200, localMs)).toFixed(3);
    feishuStatus.textContent = localMs >= 7800 ? dict['s3.feishuDone'] : dict['s3.feishuStatus'];

    // Bottom Handoff Banner
    const banner = document.getElementById('s3-handoff-banner');
    const banP = easeOutBack(invLerp(6800, 7700, localMs));
    banner.style.opacity = clamp(invLerp(6800, 7400, localMs), 0, 1).toFixed(3);
    banner.style.transform = `translateY(${((1 - clamp(banP, 0, 1)) * 24).toFixed(1)}px)`;
  }

  function renderScene4(localMs) {
    const superEl = document.getElementById('s4-super');
    const superP = easeOutCubic(invLerp(100, 800, localMs));
    superEl.style.opacity = superP.toFixed(3);
    superEl.style.transform = `translateY(${((1 - superP) * -20).toFixed(1)}px)`;

    // Fan-out beams + animated energy dots
    ['l', 'r'].forEach((side, idx) => {
      const path = document.getElementById(`s4-path-${side}`);
      const dot = document.getElementById(`s4-dot-${side}`);
      const len = path.getTotalLength();
      const draw = easeOutCubic(invLerp(750, 1700, localMs));
      path.style.strokeDasharray = `${len}`;
      path.style.strokeDashoffset = `${len * (1 - draw)}`;

      const cyc = ((localMs / 1300) + idx * 0.35) % 1;
      const pt = path.getPointAtLength(cyc * len);
      dot.setAttribute('cx', pt.x.toFixed(1));
      dot.setAttribute('cy', pt.y.toFixed(1));
      dot.setAttribute('opacity', draw > 0.7 ? '1' : '0');
    });

    // Parallel Subagent Cards + Progress Bars
    const subL = document.getElementById('s4-sub-l');
    const subR = document.getElementById('s4-sub-r');
    const cardP = easeOutCubic(invLerp(1200, 2100, localMs));
    subL.style.opacity = cardP.toFixed(3);
    subL.style.transform = `translateX(${((1 - cardP) * -32).toFixed(1)}px)`;
    subR.style.opacity = cardP.toFixed(3);
    subR.style.transform = `translateX(${((1 - cardP) * 32).toFixed(1)}px)`;

    const progL = easeInOutCubic(invLerp(2000, 4600, localMs));
    const progR = easeInOutCubic(invLerp(2150, 4900, localMs));
    document.getElementById('s4-prog-l').style.width = `${(progL * 100).toFixed(1)}%`;
    document.getElementById('s4-prog-r').style.width = `${(progR * 100).toFixed(1)}%`;

    document.getElementById('s4-res-l').style.opacity = easeOutCubic(invLerp(4500, 5100, localMs)).toFixed(3);
    document.getElementById('s4-res-r').style.opacity = easeOutCubic(invLerp(4800, 5400, localMs)).toFixed(3);

    // Consensus Pill
    const cons = document.getElementById('s4-consensus');
    const consP = easeOutBack(invLerp(5200, 6000, localMs));
    cons.style.opacity = clamp(invLerp(5200, 5800, localMs), 0, 1).toFixed(3);
    cons.style.transform = `scale(${lerp(0.88, 1, clamp(consP, 0, 1)).toFixed(3)})`;

    // OneMemory Vault rises smoothly
    const vault = document.getElementById('s4-vault');
    const vaultP = easeOutCubic(invLerp(2500, 3500, localMs));
    vault.style.opacity = vaultP.toFixed(3);
    vault.style.transform = `translateY(${((1 - vaultP) * 28).toFixed(1)}px)`;
  }

  function renderScene5(localMs) {
    const meshPanel = document.getElementById('s5-mesh-panel');
    const upgPanel = document.getElementById('s5-upg-panel');

    const mp = easeOutCubic(invLerp(150, 1000, localMs));
    const up = easeOutCubic(invLerp(450, 1300, localMs));
    meshPanel.style.opacity = mp.toFixed(3);
    meshPanel.style.transform = `translateY(${((1 - mp) * 28).toFixed(1)}px)`;
    upgPanel.style.opacity = up.toFixed(3);
    upgPanel.style.transform = `translateY(${((1 - up) * 28).toFixed(1)}px)`;

    // Animate 3 Yamux packets across mesh lines
    const segs = [
      { id: 'mesh-pkt-1', x1: 120, y1: 95, x2: 300, y2: 355, speed: 1500, off: 0.0 },
      { id: 'mesh-pkt-2', x1: 480, y1: 95, x2: 300, y2: 355, speed: 1700, off: 0.4 },
      { id: 'mesh-pkt-3', x1: 120, y1: 95, x2: 480, y2: 95,  speed: 2100, off: 0.2 },
    ];
    segs.forEach((s) => {
      const el = document.getElementById(s.id);
      const raw = ((localMs / s.speed) + s.off) % 2;
      const t = raw <= 1 ? raw : 2 - raw; // ping-pong bidirectional Yamux relay
      el.setAttribute('cx', lerp(s.x1, s.x2, t).toFixed(1));
      el.setAttribute('cy', lerp(s.y1, s.y2, t).toFixed(1));
    });

    // Zero-loss self-upgrade 4 sequential steps
    for (let i = 0; i < 4; i++) {
      const step = document.getElementById(`upg-${i}`);
      const active = localMs >= 1600 + i * 1150;
      step.classList.toggle('active', active);
    }
  }

  function renderScene6(localMs) {
    const emblem = document.getElementById('s6-emblem');
    const brand = document.getElementById('s6-brand');
    const tag = document.getElementById('s6-tagline');
    const card = document.getElementById('s6-install');
    const badges = document.getElementById('s6-badges');
    const url = document.getElementById('s6-url');

    const ep = easeOutBack(invLerp(0, 950, localMs));
    emblem.style.opacity = clamp(invLerp(0, 600, localMs), 0, 1).toFixed(3);
    emblem.style.transform = `scale(${lerp(0.55, 1, ep).toFixed(3)})`;

    const bp = easeOutCubic(invLerp(350, 1100, localMs));
    brand.style.opacity = bp.toFixed(3);
    brand.style.transform = `translateY(${((1 - bp) * 22).toFixed(1)}px)`;

    const tp = easeOutCubic(invLerp(650, 1350, localMs));
    tag.style.opacity = tp.toFixed(3);
    tag.style.transform = `translateY(${((1 - tp) * 18).toFixed(1)}px)`;

    const cp = easeOutCubic(invLerp(1000, 1650, localMs));
    card.style.opacity = cp.toFixed(3);
    card.style.transform = `translateY(${((1 - cp) * 24).toFixed(1)}px)`;

    // Crisp One-Line Typewriter
    const cmd1 = 'curl -fsSL https://raw.githubusercontent.com/TyrantLucifer/axon/main/scripts/install.sh | bash';
    const cmd2 = 'npm i -g @tyrantlucifer/axon-cli';

    const p1 = invLerp(1350, 3400, localMs);
    document.getElementById('s6-cmd-1').textContent = typeSlice(cmd1, p1);
    document.getElementById('s6-cur-1').style.opacity = p1 > 0 && p1 < 1 ? '1' : '0';

    const cmd2Wrap = document.getElementById('s6-cmd-2-wrap');
    cmd2Wrap.style.opacity = localMs >= 3350 ? '1' : '0';
    const p2 = invLerp(3500, 4450, localMs);
    document.getElementById('s6-cmd-2').textContent = typeSlice(cmd2, p2);
    document.getElementById('s6-cur-2').style.opacity = p2 > 0 && p2 < 1 ? '1' : '0';

    const bdp = easeOutCubic(invLerp(4300, 5150, localMs));
    badges.style.opacity = bdp.toFixed(3);
    badges.style.transform = `translateY(${((1 - bdp) * 18).toFixed(1)}px)`;

    const up = easeOutCubic(invLerp(4700, 5500, localMs));
    url.style.opacity = up.toFixed(3);
  }

  // =========================================================================
  // Master Deterministic Render Function (0ms .. 50000ms)
  // =========================================================================

  function formatTime(ms) {
    const clamped = clamp(ms, 0, DURATION_MS);
    const totalSec = clamped / 1000;
    const mins = Math.floor(totalSec / 60);
    const secs = Math.floor(totalSec % 60);
    const tenths = Math.floor((clamped % 1000) / 100);
    return `${String(mins).padStart(2, '0')}:${String(secs).padStart(2, '0')}.${tenths}`;
  }

  function renderAt(timeMs) {
    const t = clamp(timeMs, 0, DURATION_MS);
    state.timeMs = t;

    // Determine active scene
    let activeIdx = SCENES.length - 1;
    for (let i = 0; i < SCENES.length; i++) {
      if (t >= SCENES[i].start && t < SCENES[i].end) {
        activeIdx = i;
        break;
      }
    }

    // Draw background canvas
    drawBackground(t, activeIdx);

    // Cross-fade scenes cleanly over 420ms boundaries
    const fadeMs = 420;
    for (let i = 0; i < SCENES.length; i++) {
      const sc = SCENES[i];
      const el = sceneEls[i];
      const visible = t >= sc.start - 50 && t <= sc.end + fadeMs;
      if (!visible) {
        el.style.opacity = '0';
        el.style.visibility = 'hidden';
        continue;
      }

      const fadeIn = i === 0 ? easeOutCubic(invLerp(0, 350, t)) : easeOutCubic(invLerp(sc.start, sc.start + fadeMs, t));
      const fadeOut = i === SCENES.length - 1 ? 1 : 1 - easeInOutCubic(invLerp(sc.end - fadeMs, sc.end, t));
      const opacity = clamp(Math.min(fadeIn, fadeOut), 0, 1);

      el.style.visibility = opacity > 0.005 ? 'visible' : 'hidden';
      el.style.opacity = opacity.toFixed(3);
      const scale = lerp(0.985, 1, fadeIn);
      el.style.transform = `scale(${scale.toFixed(4)})`;

      const localMs = Math.max(0, t - sc.start);
      if (i === 0) renderScene1(localMs);
      else if (i === 1) renderScene2(localMs);
      else if (i === 2) renderScene3(localMs);
      else if (i === 3) renderScene4(localMs);
      else if (i === 4) renderScene5(localMs);
      else if (i === 5) renderScene6(localMs);
    }

    // Update HUD + Controls
    const curScene = SCENES[activeIdx];
    hudChapter.textContent = curScene.code;
    hudChapterName.textContent = curScene.name[state.lang];
    hudTime.textContent = formatTime(t);
    stageProgressFill.style.width = `${((t / DURATION_MS) * 100).toFixed(3)}%`;

    if (!RENDER_MODE) {
      scrubber.value = String(Math.round(t));
      const sec = Math.floor(t / 1000);
      dockTime.textContent = `00:${String(sec).padStart(2, '0')} / 00:50`;
      markerBtns.forEach((b, idx) => b.classList.toggle('active', idx === activeIdx));

      if (state.playing && state.soundEnabled) {
        triggerLiveAudioCues(t, activeIdx);
      }
    }
  }

  // =========================================================================
  // Optional Live Web Audio Synth SFX (Browser Playback)
  // =========================================================================

  function ensureAudio() {
    if (!state.audioCtx) {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (AC) state.audioCtx = new AC();
    }
    if (state.audioCtx && state.audioCtx.state === 'suspended') {
      state.audioCtx.resume();
    }
  }

  function playTone(freq, dur, type = 'sine', vol = 0.08, slideTo = null) {
    if (!state.audioCtx || !state.soundEnabled) return;
    const now = state.audioCtx.currentTime;
    const osc = state.audioCtx.createOscillator();
    const gain = state.audioCtx.createGain();
    osc.type = type;
    osc.frequency.setValueAtTime(freq, now);
    if (slideTo) osc.frequency.exponentialRampToValueAtTime(slideTo, now + dur);

    gain.gain.setValueAtTime(0.0001, now);
    gain.gain.linearRampToValueAtTime(vol, now + 0.02);
    gain.gain.exponentialRampToValueAtTime(0.0001, now + dur);

    osc.connect(gain);
    gain.connect(state.audioCtx.destination);
    osc.start(now);
    osc.stop(now + dur + 0.02);
  }

  function triggerLiveAudioCues(t, sceneIdx) {
    if (sceneIdx !== state.lastSceneIdx) {
      state.lastSceneIdx = sceneIdx;
      const rootNotes = [196, 261.6, 329.6, 392, 440, 523.25];
      playTone(rootNotes[sceneIdx] || 261.6, 0.55, 'triangle', 0.07, (rootNotes[sceneIdx] || 261.6) * 1.5);
    }

    const cues = [
      { id: 'implode', at: 5350, fn: () => playTone(120, 0.7, 'sawtooth', 0.06, 480) },
      { id: 'switch',  at: 22600, fn: () => { playTone(523.25, 0.25, 'sine', 0.07); setTimeout(() => playTone(783.99, 0.35, 'sine', 0.07), 90); } },
      { id: 'fanin',   at: 31200, fn: () => playTone(659.25, 0.4, 'triangle', 0.06, 880) },
      { id: 'cta',     at: 43200, fn: () => { playTone(261.63, 0.9, 'sine', 0.06); playTone(392.0, 0.9, 'triangle', 0.05); playTone(523.25, 1.0, 'sine', 0.05); } },
    ];

    for (const c of cues) {
      if (t >= c.at && t < c.at + 200 && !state.firedCues.has(c.id)) {
        state.firedCues.add(c.id);
        c.fn();
      }
    }
  }

  // =========================================================================
  // Playback Loop & Interactive Controls
  // =========================================================================

  function setPlaying(next) {
    state.playing = next;
    iconPlay.style.display = next ? 'none' : 'block';
    iconPause.style.display = next ? 'block' : 'none';
    if (next) {
      if (state.timeMs >= DURATION_MS - 30) {
        state.timeMs = 0;
        state.firedCues.clear();
      }
      state.lastFrameTs = performance.now();
    }
  }

  function tick(now) {
    if (!RENDER_MODE && state.playing) {
      const dt = Math.min(80, now - (state.lastFrameTs || now));
      state.lastFrameTs = now;
      const nextTime = state.timeMs + dt;
      if (nextTime >= DURATION_MS) {
        renderAt(DURATION_MS);
        setPlaying(false);
      } else {
        renderAt(nextTime);
      }
    }
    if (!RENDER_MODE) {
      requestAnimationFrame(tick);
    }
  }

  if (!RENDER_MODE) {
    btnPlay.addEventListener('click', () => setPlaying(!state.playing));
    btnRestart.addEventListener('click', () => {
      state.firedCues.clear();
      state.lastSceneIdx = -1;
      renderAt(0);
      setPlaying(true);
    });

    scrubber.addEventListener('input', (e) => {
      state.firedCues.clear();
      renderAt(Number(e.target.value));
    });

    markerBtns.forEach((btn) => {
      btn.addEventListener('click', () => {
        state.firedCues.clear();
        state.lastSceneIdx = -1;
        renderAt(Number(btn.dataset.jump));
        setPlaying(true);
      });
    });

    langBtns.forEach((btn) => {
      btn.addEventListener('click', () => applyLang(btn.dataset.langBtn));
    });

    ratioBtns.forEach((btn) => {
      btn.addEventListener('click', () => applyRatio(btn.dataset.ratioBtn));
    });

    btnAudio.addEventListener('click', () => {
      state.soundEnabled = !state.soundEnabled;
      if (state.soundEnabled) ensureAudio();
      btnAudio.classList.toggle('active', state.soundEnabled);
      btnAudio.querySelector('.audio-icon-on').style.display = state.soundEnabled ? 'block' : 'none';
      btnAudio.querySelector('.audio-icon-off').style.display = state.soundEnabled ? 'none' : 'block';
    });

    btnFullscreen.addEventListener('click', () => {
      if (!document.fullscreenElement) {
        document.documentElement.requestFullscreen?.();
      } else {
        document.exitFullscreen?.();
      }
    });

    window.addEventListener('keydown', (e) => {
      if (e.code === 'Space') {
        e.preventDefault();
        setPlaying(!state.playing);
      } else if (e.key === 'r' || e.key === 'R') {
        state.firedCues.clear();
        renderAt(0);
        setPlaying(true);
      } else if (e.key === 'ArrowRight') {
        renderAt(state.timeMs + 2000);
      } else if (e.key === 'ArrowLeft') {
        renderAt(state.timeMs - 2000);
      }
    });

    window.addEventListener('resize', fitStageToViewport);
  }

  // =========================================================================
  // Expose Deterministic Control API for Headless Video Renderer
  // =========================================================================

  window.__PROMO__ = {
    durationMs: DURATION_MS,
    seek(ms) {
      state.playing = false;
      renderAt(ms);
    },
    setLang(lang) {
      applyLang(lang);
    },
    setRatio(ratio) {
      applyRatio(ratio);
    },
    getState() {
      return { lang: state.lang, ratio: state.ratio, timeMs: state.timeMs };
    },
  };

  // Initialize
  applyLang(state.lang);
  applyRatio(state.ratio);
  renderAt(0);
  if (!RENDER_MODE) {
    setPlaying(true);
    requestAnimationFrame(tick);
  }
})();
