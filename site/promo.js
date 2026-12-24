/* ==========================================================================
   Axon 48s Beat-Synced Cinematic Launch Film
   100% locked to real audio beat grid (120.43 BPM · promo-bgm.mp3) and
   30fps audio-reactive bass/kick/high energy curves (promo-beats.js).
   ========================================================================== */

(() => {
  'use strict';

  const AUDIO_DATA = window.__PROMO_AUDIO__ || {
    fps: 30,
    bpm: 120.43,
    beatMs: 498.2,
    barMs: 1992.8,
    durationMs: 48000,
    sceneCuts: [0, 7971, 15942, 23914, 31885, 39856, 48000],
    bass: [],
    high: [],
    kick: [],
  };

  const DURATION_MS = AUDIO_DATA.durationMs || 48000;
  const BEAT_MS = AUDIO_DATA.beatMs || 498.2;
  const BAR_MS = AUDIO_DATA.barMs || 1992.8;
  const CUTS = AUDIO_DATA.sceneCuts || [0, 7971, 15942, 23914, 31885, 39856, 48000];

  const SCENES = [
    { id: 'scene-1', start: CUTS[0], end: CUTS[1], code: '01 / 06', name: { en: 'THE CHAOS',      zh: '碎片化困局' } },
    { id: 'scene-2', start: CUTS[1], end: CUTS[2], code: '02 / 06', name: { en: '6 ENGINES',      zh: '六大引擎统一' } },
    { id: 'scene-3', start: CUTS[2], end: CUTS[3], code: '03 / 06', name: { en: 'MULTI-SURFACE',  zh: '跨端无缝接管' } },
    { id: 'scene-4', start: CUTS[3], end: CUTS[4], code: '04 / 06', name: { en: 'ONEMEMORY MCP',  zh: '委派与共享记忆' } },
    { id: 'scene-5', start: CUTS[4], end: CUTS[5], code: '05 / 06', name: { en: 'MESH & UPGRADE', zh: '多机网格与热升级' } },
    { id: 'scene-6', start: CUTS[5], end: CUTS[6], code: '06 / 06', name: { en: 'LAUNCH AXON',    zh: '一行命令启程' } },
  ];

  // Key high-impact drop/hit timestamps (ms) for camera punch + neon flash
  const IMPACT_HITS = [
    { at: CUTS[1],            strength: 1.00 }, // DROP 1: Scene 2 breakbeat explosion
    { at: CUTS[2],            strength: 0.78 }, // Scene 3 downbeat cut
    { at: CUTS[2] + BEAT_MS * 10, strength: 0.85 }, // /switch codex handoff flash
    { at: CUTS[3],            strength: 0.82 }, // Scene 4 synth bass drop
    { at: CUTS[3] + BEAT_MS * 8,  strength: 0.65 }, // Consensus fan-in hit
    { at: CUTS[4],            strength: 0.80 }, // Scene 5 overdrive cut
    { at: CUTS[5],            strength: 1.00 }, // CLIMAX GLITCH DROP: Scene 6 Launch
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
      filmTitle: 'Axon Launch Film · 48s',
      sound: 'BGM',
      unmute: 'Tap for Beat-Synced Music',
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
      filmTitle: 'Axon 开源宣传片 · 48s',
      sound: '卡点音乐',
      unmute: '点击开启高燃卡点音乐',
      star: 'GitHub Star',
      m1: '1. 困局',
      m2: '2. 六引擎',
      m3: '3. 跨端切换',
      m4: '4. 记忆委派',
      m5: '5. 网格热升',
      m6: '6. 一键启程',
    },
  };

  const params = new URLSearchParams(window.location.search);
  const RENDER_MODE = params.get('render') === '1';

  const state = {
    lang: params.get('lang') === 'zh' ? 'zh' : 'en',
    ratio: params.get('ratio') === '9:16' ? '9:16' : '16:9',
    timeMs: 0,
    playing: !RENDER_MODE,
    soundEnabled: true,
    lastFrameTs: 0,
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
  const beatFlash = document.getElementById('beat-flash');
  const bgmAudio = document.getElementById('bgm-audio');
  const unmutePill = document.getElementById('unmute-pill');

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
  const easeOutQuint = (t) => 1 - Math.pow(1 - clamp(t, 0, 1), 5);
  const easeInOutCubic = (t) => {
    const x = clamp(t, 0, 1);
    return x < 0.5 ? 4 * x * x * x : 1 - Math.pow(-2 * x + 2, 3) / 2;
  };
  const easeOutBack = (t) => {
    const c1 = 1.9;
    const c3 = c1 + 1;
    const x = clamp(t, 0, 1);
    return 1 + c3 * Math.pow(x - 1, 3) + c1 * Math.pow(x - 1, 2);
  };

  function typeSlice(str, progress) {
    const n = Math.floor(clamp(progress, 0, 1) * str.length);
    return str.slice(0, n);
  }

  // Real Audio Envelope Sampler (interpolated smoothly from 30fps promo-beats.js)
  function sampleAudio(timeMs) {
    const idxF = clamp((timeMs / 1000) * AUDIO_DATA.fps, 0, Math.max(0, AUDIO_DATA.bass.length - 1));
    const i0 = Math.floor(idxF);
    const i1 = Math.min(AUDIO_DATA.bass.length - 1, i0 + 1);
    const frac = idxF - i0;

    const get = (arr) => (arr.length ? lerp(arr[i0] || 0, arr[i1] || 0, frac) / 99 : 0);
    const bass = get(AUDIO_DATA.bass);
    const high = get(AUDIO_DATA.high);
    const kick = get(AUDIO_DATA.kick);

    // Musical beat phase (exact 120.43 BPM grid)
    const beatPos = timeMs / BEAT_MS;
    const beatFrac = beatPos - Math.floor(beatPos);
    const gridPulse = Math.exp(-beatFrac * 7.5);
    const barFrac = (timeMs % BAR_MS) / BAR_MS;
    const barPulse = Math.exp(-barFrac * 10);

    // Combined real kick + musical grid punch
    const punch = clamp(Math.max(kick, gridPulse * (timeMs >= CUTS[1] ? 0.85 : 0.35)), 0, 1);

    // Impact drop flash envelope
    let dropImpact = 0;
    for (const h of IMPACT_HITS) {
      const dt = timeMs - h.at;
      if (dt >= 0 && dt < 420) {
        dropImpact = Math.max(dropImpact, Math.exp(-(dt / 115)) * h.strength);
      }
    }

    return { bass, high, kick, punch, gridPulse, barPulse, beatPos, beatFrac, dropImpact };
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
  const PARTICLES = Array.from({ length: 74 }, () => ({
    x: rand(),
    y: rand(),
    vx: (rand() - 0.5) * 0.028,
    vy: (rand() - 0.5) * 0.028,
    r: 1.5 + rand() * 2.8,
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
    if (backLink) backLink.href = `index.html?lang=${state.lang}`;
    renderAt(state.timeMs);
  }

  // =========================================================================
  // Scene 2 Dynamic Connector SVG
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
          <path id="s2-line-${i}" d="${c.d}" fill="none" stroke="${c.color}" stroke-opacity="0.42" stroke-width="3.2" stroke-linecap="round"/>
          <circle id="s2-pkt-${i}" r="7" fill="${c.color}"/>
        `
      )
      .join('');
  }

  // =========================================================================
  // Beat-Reactive Background Canvas + Live Audio Spectrum + Kick Shockwaves
  // =========================================================================

  const SCENE_PALETTES = [
    ['251, 113, 133', '251, 191, 36'],  // S1 Chaos (Rose / Amber)
    ['34, 211, 238',  '129, 140, 248'], // S2 Drop 1 (Cyan / Indigo)
    ['52, 211, 153',  '34, 211, 238'],  // S3 Multi-Surface (Emerald / Cyan)
    ['129, 140, 248', '56, 189, 248'],  // S4 Delegation (Indigo / Sky)
    ['34, 211, 238',  '52, 211, 153'],  // S5 NodeMesh (Cyan / Emerald)
    ['34, 211, 238',  '167, 139, 250'], // S6 Climax Finale (Cyan / Violet)
  ];

  function drawBackground(timeMs, sceneIdx, audio) {
    const w = bgCanvas.width;
    const h = bgCanvas.height;
    const tSec = timeMs / 1000;
    const pal = SCENE_PALETTES[sceneIdx] || SCENE_PALETTES[0];

    bgCtx.fillStyle = '#060912';
    bgCtx.fillRect(0, 0, w, h);

    // Beat-pumping radial auroras
    const auroraBoost = 0.20 + audio.bass * 0.20 + audio.dropImpact * 0.22;
    const ax1 = w * (0.24 + 0.08 * Math.sin(tSec * 0.7));
    const ay1 = h * (0.24 + 0.06 * Math.cos(tSec * 0.55));
    const r1 = Math.max(w, h) * (0.52 + audio.punch * 0.1);
    const g1 = bgCtx.createRadialGradient(ax1, ay1, 20, ax1, ay1, r1);
    g1.addColorStop(0, `rgba(${pal[0]}, ${auroraBoost.toFixed(3)})`);
    g1.addColorStop(1, 'rgba(6, 9, 18, 0)');
    bgCtx.fillStyle = g1;
    bgCtx.fillRect(0, 0, w, h);

    const ax2 = w * (0.76 + 0.07 * Math.cos(tSec * 0.62));
    const ay2 = h * (0.74 + 0.06 * Math.sin(tSec * 0.65));
    const r2 = Math.max(w, h) * (0.48 + audio.high * 0.09);
    const g2 = bgCtx.createRadialGradient(ax2, ay2, 20, ax2, ay2, r2);
    g2.addColorStop(0, `rgba(${pal[1]}, ${(auroraBoost * 0.92).toFixed(3)})`);
    g2.addColorStop(1, 'rgba(6, 9, 18, 0)');
    bgCtx.fillStyle = g2;
    bgCtx.fillRect(0, 0, w, h);

    // Moving Dot Grid flashing slightly brighter on kicks
    const spacing = 48;
    const driftX = (tSec * 22) % spacing;
    const driftY = (tSec * 14) % spacing;
    const dotAlpha = 0.11 + audio.punch * 0.14;
    bgCtx.fillStyle = `rgba(148, 163, 184, ${dotAlpha.toFixed(3)})`;
    for (let x = driftX; x < w; x += spacing) {
      for (let y = driftY; y < h; y += spacing) {
        bgCtx.fillRect(x, y, 2, 2);
      }
    }

    // Expanding Beat Shockwave Ring from center on every beat after Drop 1
    if (timeMs >= CUTS[1]) {
      const ringR = lerp(80, Math.min(w, h) * 0.62, easeOutCubic(audio.beatFrac));
      const ringAlpha = (1 - audio.beatFrac) * (0.14 + audio.bass * 0.22);
      bgCtx.strokeStyle = `rgba(${pal[0]}, ${ringAlpha.toFixed(3)})`;
      bgCtx.lineWidth = 2 + audio.punch * 3;
      bgCtx.beginPath();
      bgCtx.arc(w * 0.5, h * 0.52, ringR, 0, Math.PI * 2);
      bgCtx.stroke();
    }

    // Neural Particles with beat velocity surge
    const speedMult = timeMs >= CUTS[1] ? 1.55 : 0.85;
    const pts = PARTICLES.map((p) => {
      const px = (((p.x + p.vx * tSec * speedMult) % 1) + 1) % 1;
      const py = (((p.y + p.vy * tSec * speedMult) % 1) + 1) % 1;
      return {
        x: px * w,
        y: py * h,
        r: p.r * (1 + audio.punch * 0.45),
        alpha: 0.28 + 0.35 * audio.punch + 0.2 * (0.5 + 0.5 * Math.sin(tSec * 2.2 + p.phase)),
        color: p.hue === 0 ? '34,211,238' : p.hue === 1 ? '129,140,248' : '52,211,153',
      };
    });

    const maxDist = Math.min(w, h) * 0.15;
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
          const alpha = (1 - dist / maxDist) * (0.12 + audio.high * 0.14);
          bgCtx.strokeStyle = `rgba(${pal[0]}, ${alpha.toFixed(3)})`;
          bgCtx.beginPath();
          bgCtx.moveTo(a.x, a.y);
          bgCtx.lineTo(b.x, b.y);
          bgCtx.stroke();
        }
      }
    }

    for (const p of pts) {
      bgCtx.fillStyle = `rgba(${p.color}, ${clamp(p.alpha, 0, 0.95).toFixed(3)})`;
      bgCtx.beginPath();
      bgCtx.arc(p.x, p.y, p.r, 0, Math.PI * 2);
      bgCtx.fill();
    }

    // Sleek Bottom Live Audio-Reactive Spectrum Bars (36 bars mirrored symmetrically)
    const numBars = 36;
    const barZoneW = w * 0.72;
    const startX = (w - barZoneW) * 0.5;
    const slotW = barZoneW / numBars;
    const barW = Math.max(4, slotW * 0.52);
    const maxBarH = state.ratio === '9:16' ? 54 : 44;

    for (let i = 0; i < numBars; i++) {
      const distCenter = Math.abs(i - (numBars - 1) / 2) / (numBars / 2);
      const wave = 0.5 + 0.5 * Math.sin(tSec * 14 + i * 0.75);
      const bandMix = distCenter < 0.45 ? audio.bass : audio.high;
      const energy = clamp((bandMix * 0.85 + audio.punch * 0.45) * (0.55 + 0.45 * wave) * (1 - distCenter * 0.52), 0.04, 1);
      const bh = energy * maxBarH;
      const bx = startX + i * slotW + (slotW - barW) * 0.5;
      const by = h - 7 - bh;
      const colorMix = distCenter < 0.5 ? pal[0] : pal[1];
      bgCtx.fillStyle = `rgba(${colorMix}, ${(0.28 + energy * 0.55).toFixed(3)})`;
      bgCtx.fillRect(bx, by, barW, bh);
    }
  }

  // =========================================================================
  // Beat-Locked Per-Scene Renderers
  // =========================================================================

  function renderScene1(localMs, audio) {
    const isPortrait = state.ratio === '9:16';
    const baseRots = [-3.2, 2.8, 2.2, -2.6];
    // Implosion locks right to Bar 4 (5978ms -> 7550ms) leading into DROP 1 at 7971ms
    const implode = easeInOutCubic(invLerp(BAR_MS * 2.85, BAR_MS * 3.72, localMs));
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

    // Vibration jitter intensifies during riser Bars 3-4
    const riserIntensity = invLerp(BAR_MS * 1.8, BAR_MS * 3.4, localMs) * (1 - implode);

    for (let i = 0; i < 4; i++) {
      const card = document.getElementById(`chaos-${i}`);
      const alertEl = document.getElementById(`alert-${i}`);

      // Slam in on EXACT Beats 1, 2, 3, 4!
      const enter = easeOutBack(invLerp(i * BEAT_MS, i * BEAT_MS + 260, localMs));
      // Crimson alerts slam on EXACT Bar 2 Beats 1, 2, 3, 4!
      const alertStart = BAR_MS + i * BEAT_MS;
      const alertP = easeOutBack(invLerp(alertStart, alertStart + 220, localMs));

      const jitterX = Math.sin(localMs * 0.09 + i * 2.1) * 5 * riserIntensity * (0.4 + audio.high);
      const jitterY = Math.cos(localMs * 0.11 + i * 1.7) * 4 * riserIntensity * (0.4 + audio.high);

      const tx = lerp(0, centers[i].dx, implode) + jitterX;
      const ty = lerp((1 - clamp(enter, 0, 1)) * 55, centers[i].dy, implode) + jitterY;
      const sc = lerp(lerp(0.84, 1, clamp(enter, 0, 1)), 0.12, implode);
      const rot = lerp(baseRots[i], baseRots[i] * 3.8, implode);
      const op = clamp(invLerp(i * BEAT_MS, i * BEAT_MS + 140, localMs), 0, 1) * (1 - invLerp(BAR_MS * 3.4, BAR_MS * 3.72, localMs));

      card.style.opacity = op.toFixed(3);
      card.style.transform = `translate3d(${tx.toFixed(1)}px, ${ty.toFixed(1)}px, 0) scale(${sc.toFixed(3)}) rotate(${rot.toFixed(2)}deg)`;

      alertEl.style.opacity = clamp(invLerp(alertStart, alertStart + 90, localMs), 0, 1).toFixed(3);
      alertEl.style.transform = `scale(${lerp(1.26, 1, clamp(alertP, 0, 1)).toFixed(3)})`;
    }

    const header = document.querySelector('.s1-header');
    header.style.opacity = (1 - invLerp(BAR_MS * 2.95, BAR_MS * 3.45, localMs)).toFixed(3);

    // Singularity Axon Core charges right before DROP 1 (7971ms)
    const sing = document.getElementById('s1-singularity');
    const shock = document.getElementById('s1-shockwave');
    const charge = easeOutBack(invLerp(BAR_MS * 3.25, BAR_MS * 3.92, localMs));
    sing.style.opacity = clamp(invLerp(BAR_MS * 3.2, BAR_MS * 3.55, localMs), 0, 1).toFixed(3);
    sing.style.transform = `translate(-50%, -50%) scale(${lerp(0.15, 1.15 + audio.punch * 0.08, charge).toFixed(3)})`;

    const shockP = easeOutCubic(invLerp(BAR_MS * 3.55, BAR_MS * 4.0, localMs));
    shock.style.opacity = (shockP > 0 ? (1 - shockP) * 0.95 : 0).toFixed(3);
    shock.style.transform = `translate(-50%, -50%) scale(${lerp(0.25, 4.4, shockP).toFixed(3)})`;
  }

  function renderScene2(localMs, audio) {
    const hub = document.getElementById('s2-hub');
    const outerRing = document.getElementById('hub-ring-outer');
    const innerRing = document.getElementById('hub-ring-inner');
    const hubEnter = easeOutBack(invLerp(0, 320, localMs));

    // Hub visibly THUMPS on every kick drum!
    const kickBounce = 1 + audio.punch * 0.055;
    hub.style.opacity = clamp(invLerp(0, 160, localMs), 0, 1).toFixed(3);
    hub.style.transform = `scale(${(lerp(0.55, 1, hubEnter) * kickBounce).toFixed(4)})`;
    outerRing.style.transform = `rotate(${(localMs * 0.035 + audio.punch * 6).toFixed(1)}deg)`;
    innerRing.style.transform = `rotate(${(-localMs * 0.048).toFixed(1)}deg)`;

    // 6 Engines slam in on EXACT consecutive beats (Beats 1..6 of Scene 2)!
    for (let i = 0; i < 6; i++) {
      const node = document.getElementById(`eng-${i}`);
      const hitAt = i * (BEAT_MS * 0.5) + 180; // Crisp 8th-note rapid cascade!
      const p = easeOutBack(invLerp(hitAt, hitAt + 280, localMs));
      const op = clamp(invLerp(hitAt, hitAt + 120, localMs), 0, 1);
      const xShift = (i < 3 ? -54 : 54) * (1 - clamp(p, 0, 1));
      const pulse = 1 + audio.punch * 0.018;
      node.style.opacity = op.toFixed(3);
      node.style.transform = `translate3d(${xShift.toFixed(1)}px, 0, 0) scale(${(lerp(0.92, 1, clamp(p, 0, 1)) * pulse).toFixed(4)})`;

      const pathEl = document.getElementById(`s2-line-${i}`);
      const pktEl = document.getElementById(`s2-pkt-${i}`);
      if (pathEl && pktEl) {
        const len = pathEl.getTotalLength();
        const drawP = easeOutQuint(invLerp(hitAt + 80, hitAt + 480, localMs));
        pathEl.style.strokeDasharray = `${len}`;
        pathEl.style.strokeDashoffset = `${len * (1 - drawP)}`;

        // Packets race locked to exact bar rhythm
        const cycle = ((localMs / (BEAT_MS * 2)) + i * 0.166) % 1;
        const pt = pathEl.getPointAtLength(cycle * len);
        pktEl.setAttribute('cx', pt.x.toFixed(1));
        pktEl.setAttribute('cy', pt.y.toFixed(1));
        pktEl.setAttribute('r', (6 + audio.punch * 3.5).toFixed(1));
        pktEl.setAttribute('opacity', drawP > 0.7 ? '1' : '0');
      }
    }

    // Bottom spec strip slams on Bar 3 Beat 1
    const strip = document.getElementById('s2-strip');
    const stripP = easeOutBack(invLerp(BAR_MS * 1.95, BAR_MS * 1.95 + 320, localMs));
    strip.style.opacity = clamp(invLerp(BAR_MS * 1.95, BAR_MS * 1.95 + 160, localMs), 0, 1).toFixed(3);
    strip.style.transform = `translateY(${((1 - clamp(stripP, 0, 1)) * 26).toFixed(1)}px)`;
  }

  function renderScene3(localMs, audio) {
    const dict = TEXT[state.lang];
    const ribbon = document.getElementById('s3-ribbon');
    const enginePill = document.getElementById('s3-engine-pill');
    const feishuStatus = document.getElementById('s3-feishu-status');
    const webBadge = document.getElementById('s3-web-badge');
    const webTest = document.getElementById('s3-web-test');

    const ribP = easeOutQuint(invLerp(0, 260, localMs));
    ribbon.style.opacity = ribP.toFixed(3);
    ribbon.style.transform = `translateY(${((1 - ribP) * -18).toFixed(1)}px) scale(${(1 + audio.punch * 0.015).toFixed(4)})`;

    // 3 Surface cards slam on Beats 1, 3, 5!
    const cardStarts = [0, BEAT_MS * 2, BAR_MS];
    for (let i = 0; i < 3; i++) {
      const card = document.getElementById(`s3-card-${i}`);
      const enter = easeOutBack(invLerp(cardStarts[i], cardStarts[i] + 300, localMs));
      const op = clamp(invLerp(cardStarts[i], cardStarts[i] + 140, localMs), 0, 1);
      card.style.opacity = op.toFixed(3);
      card.style.transform = `translateY(${((1 - clamp(enter, 0, 1)) * 42).toFixed(1)}px)`;
    }

    // Web diff lines pop on exact 8th notes across Bar 2
    const diffIds = ['diff-l1', 'diff-l2', 'diff-l3', 'diff-l4'];
    diffIds.forEach((id, idx) => {
      const el = document.getElementById(id);
      const t0 = BEAT_MS * 2.5 + idx * (BEAT_MS * 0.5);
      el.style.opacity = easeOutCubic(invLerp(t0, t0 + 140, localMs)).toFixed(3);
    });

    // Terminal typing locked to Bar 2 -> Bar 3
    const cmd1 = 'axon attach sess_8f2a';
    const cmd1P = invLerp(BAR_MS + 180, BAR_MS + BEAT_MS * 2.2, localMs);
    document.getElementById('s3-tui-cmd1').textContent = typeSlice(cmd1, cmd1P);
    document.getElementById('s3-cur1').style.opacity = cmd1P > 0 && cmd1P < 1 ? '1' : '0';

    document.getElementById('s3-tui-out1').style.opacity = easeOutCubic(invLerp(BAR_MS + BEAT_MS * 2.4, BAR_MS + BEAT_MS * 2.9, localMs)).toFixed(3);

    // /switch codex executes cleanly right into the Bar 3 Beat 3 HANDOFF HIT (BEAT_MS * 10 = 4982ms)
    const cmd2Start = BAR_MS * 2;
    const cmd2Row = document.getElementById('s3-tui-cmd2-row');
    cmd2Row.style.opacity = localMs >= cmd2Start ? '1' : '0';
    const cmd2 = '/switch codex';
    const cmd2P = invLerp(cmd2Start + 60, cmd2Start + BEAT_MS * 1.7, localMs);
    document.getElementById('s3-tui-cmd2').textContent = typeSlice(cmd2, cmd2P);
    document.getElementById('s3-cur2').style.opacity = cmd2P > 0 && cmd2P < 1 ? '1' : '0';

    const handoffAt = BEAT_MS * 10; // Exact Bar 3 Beat 3!
    const passAt = BAR_MS * 3;      // Exact Bar 4 Beat 1!
    const switched = localMs >= handoffAt;
    document.getElementById('s3-tui-handoff').style.opacity = easeOutCubic(invLerp(handoffAt, handoffAt + 180, localMs)).toFixed(3);
    document.getElementById('s3-tui-pass').style.opacity = easeOutCubic(invLerp(passAt, passAt + 180, localMs)).toFixed(3);

    enginePill.textContent = switched ? 'ENGINE: CODEX (HANDOFF)' : 'ENGINE: CLAUDE CODE';
    enginePill.classList.toggle('switched', switched);

    webBadge.textContent = switched ? 'codex · verified' : 'claude · streaming';
    webTest.style.opacity = easeOutCubic(invLerp(passAt, passAt + 180, localMs)).toFixed(3);
    feishuStatus.textContent = localMs >= passAt ? dict['s3.feishuDone'] : dict['s3.feishuStatus'];

    const banner = document.getElementById('s3-handoff-banner');
    const banP = easeOutBack(invLerp(handoffAt, handoffAt + 320, localMs));
    banner.style.opacity = clamp(invLerp(handoffAt, handoffAt + 140, localMs), 0, 1).toFixed(3);
    banner.style.transform = `translateY(${((1 - clamp(banP, 0, 1)) * 28).toFixed(1)}px) scale(${(1 + (switched ? audio.punch * 0.024 : 0)).toFixed(4)})`;
  }

  function renderScene4(localMs, audio) {
    const superEl = document.getElementById('s4-super');
    const superP = easeOutBack(invLerp(0, 280, localMs));
    superEl.style.opacity = clamp(invLerp(0, 140, localMs), 0, 1).toFixed(3);
    superEl.style.transform = `translateY(${((1 - clamp(superP, 0, 1)) * -26).toFixed(1)}px) scale(${(1 + audio.punch * 0.016).toFixed(4)})`;

    // Fan-out beams shoot out on Beat 2 (498ms)
    ['l', 'r'].forEach((side, idx) => {
      const path = document.getElementById(`s4-path-${side}`);
      const dot = document.getElementById(`s4-dot-${side}`);
      const len = path.getTotalLength();
      const draw = easeOutQuint(invLerp(BEAT_MS * 0.8, BEAT_MS * 1.9, localMs));
      path.style.strokeDasharray = `${len}`;
      path.style.strokeDashoffset = `${len * (1 - draw)}`;

      const cyc = ((localMs / (BEAT_MS * 1.5)) + idx * 0.35) % 1;
      const pt = path.getPointAtLength(cyc * len);
      dot.setAttribute('cx', pt.x.toFixed(1));
      dot.setAttribute('cy', pt.y.toFixed(1));
      dot.setAttribute('r', (5.5 + audio.punch * 3).toFixed(1));
      dot.setAttribute('opacity', draw > 0.65 ? '1' : '0');
    });

    // Subagents slam on Beat 3 (996ms)
    const subL = document.getElementById('s4-sub-l');
    const subR = document.getElementById('s4-sub-r');
    const cardP = easeOutBack(invLerp(BEAT_MS * 2, BEAT_MS * 2 + 300, localMs));
    const cardOp = clamp(invLerp(BEAT_MS * 2, BEAT_MS * 2 + 140, localMs), 0, 1);
    subL.style.opacity = cardOp.toFixed(3);
    subL.style.transform = `translateX(${((1 - clamp(cardP, 0, 1)) * -44).toFixed(1)}px)`;
    subR.style.opacity = cardOp.toFixed(3);
    subR.style.transform = `translateX(${((1 - clamp(cardP, 0, 1)) * 44).toFixed(1)}px)`;

    // Progress bars race to 100% right on Bar 3 Beat 1 (BEAT_MS * 8 = 3986ms)
    const progL = easeInOutCubic(invLerp(BEAT_MS * 2.5, BEAT_MS * 7.6, localMs));
    const progR = easeInOutCubic(invLerp(BEAT_MS * 2.8, BEAT_MS * 7.9, localMs));
    document.getElementById('s4-prog-l').style.width = `${(progL * 100).toFixed(1)}%`;
    document.getElementById('s4-prog-r').style.width = `${(progR * 100).toFixed(1)}%`;

    document.getElementById('s4-res-l').style.opacity = easeOutCubic(invLerp(BEAT_MS * 7.5, BEAT_MS * 8.0, localMs)).toFixed(3);
    document.getElementById('s4-res-r').style.opacity = easeOutCubic(invLerp(BEAT_MS * 7.8, BEAT_MS * 8.3, localMs)).toFixed(3);

    // Consensus slams on Bar 3 Beat 1 (3986ms)
    const consAt = BAR_MS * 2;
    const cons = document.getElementById('s4-consensus');
    const consP = easeOutBack(invLerp(consAt, consAt + 300, localMs));
    cons.style.opacity = clamp(invLerp(consAt, consAt + 140, localMs), 0, 1).toFixed(3);
    cons.style.transform = `scale(${(lerp(0.84, 1, clamp(consP, 0, 1)) * (1 + audio.punch * 0.025)).toFixed(4)})`;

    // OneMemory Vault locks in on Bar 3 Beat 3 (4982ms)
    const vaultAt = BEAT_MS * 10;
    const vault = document.getElementById('s4-vault');
    const vaultP = easeOutBack(invLerp(vaultAt, vaultAt + 320, localMs));
    vault.style.opacity = clamp(invLerp(vaultAt, vaultAt + 140, localMs), 0, 1).toFixed(3);
    vault.style.transform = `translateY(${((1 - clamp(vaultP, 0, 1)) * 34).toFixed(1)}px)`;
  }

  function renderScene5(localMs, audio) {
    const meshPanel = document.getElementById('s5-mesh-panel');
    const upgPanel = document.getElementById('s5-upg-panel');

    const mp = easeOutBack(invLerp(0, 300, localMs));
    const up = easeOutBack(invLerp(BEAT_MS, BEAT_MS + 300, localMs));
    meshPanel.style.opacity = clamp(invLerp(0, 140, localMs), 0, 1).toFixed(3);
    meshPanel.style.transform = `translateY(${((1 - clamp(mp, 0, 1)) * 36).toFixed(1)}px)`;
    upgPanel.style.opacity = clamp(invLerp(BEAT_MS, BEAT_MS + 140, localMs), 0, 1).toFixed(3);
    upgPanel.style.transform = `translateY(${((1 - clamp(up, 0, 1)) * 36).toFixed(1)}px)`;

    // Yamux packets race synced to BPM
    const segs = [
      { id: 'mesh-pkt-1', x1: 120, y1: 95, x2: 300, y2: 355, speed: BEAT_MS * 2,   off: 0.0 },
      { id: 'mesh-pkt-2', x1: 480, y1: 95, x2: 300, y2: 355, speed: BEAT_MS * 2,   off: 0.5 },
      { id: 'mesh-pkt-3', x1: 120, y1: 95, x2: 480, y2: 95,  speed: BEAT_MS * 2.5, off: 0.25 },
    ];
    segs.forEach((s) => {
      const el = document.getElementById(s.id);
      const raw = ((localMs / s.speed) + s.off) % 2;
      const t = raw <= 1 ? raw : 2 - raw;
      el.setAttribute('cx', lerp(s.x1, s.x2, t).toFixed(1));
      el.setAttribute('cy', lerp(s.y1, s.y2, t).toFixed(1));
      el.setAttribute('r', (5.5 + audio.punch * 3).toFixed(1));
    });

    // 4 Zero-Loss Self-Upgrade steps light up BAM-BAM-BAM-BAM on exact Beats 4, 6, 8, 10!
    for (let i = 0; i < 4; i++) {
      const step = document.getElementById(`upg-${i}`);
      const hitAt = BAR_MS + i * (BEAT_MS * 2);
      const active = localMs >= hitAt;
      step.classList.toggle('active', active);
      const justHit = active && localMs - hitAt < 260 ? Math.exp(-((localMs - hitAt) / 90)) : 0;
      step.style.transform = `scale(${(1 + justHit * 0.035).toFixed(4)})`;
    }
  }

  function renderScene6(localMs, audio) {
    const emblem = document.getElementById('s6-emblem');
    const brand = document.getElementById('s6-brand');
    const tag = document.getElementById('s6-tagline');
    const card = document.getElementById('s6-install');
    const badges = document.getElementById('s6-badges');
    const url = document.getElementById('s6-url');

    // Beat 1 (0ms) CLIMAX DROP: Emblem explodes in & dances to every glitch kick!
    const ep = easeOutBack(invLerp(0, 320, localMs));
    emblem.style.opacity = clamp(invLerp(0, 120, localMs), 0, 1).toFixed(3);
    emblem.style.transform = `scale(${(lerp(0.45, 1, ep) * (1 + audio.punch * 0.06)).toFixed(4)})`;

    // Beat 2: Brand title slams
    const bp = easeOutBack(invLerp(BEAT_MS, BEAT_MS + 280, localMs));
    brand.style.opacity = clamp(invLerp(BEAT_MS, BEAT_MS + 120, localMs), 0, 1).toFixed(3);
    brand.style.transform = `translateY(${((1 - clamp(bp, 0, 1)) * 28).toFixed(1)}px)`;

    // Beat 3: Tagline slams
    const tp = easeOutCubic(invLerp(BEAT_MS * 2, BEAT_MS * 2 + 240, localMs));
    tag.style.opacity = tp.toFixed(3);
    tag.style.transform = `translateY(${((1 - tp) * 20).toFixed(1)}px)`;

    // Beat 4: Install card slams
    const cp = easeOutBack(invLerp(BEAT_MS * 3, BEAT_MS * 3 + 280, localMs));
    card.style.opacity = clamp(invLerp(BEAT_MS * 3, BEAT_MS * 3 + 120, localMs), 0, 1).toFixed(3);
    card.style.transform = `translateY(${((1 - clamp(cp, 0, 1)) * 28).toFixed(1)}px)`;

    // Rapid rhythmic typewriter across Bar 2 -> Bar 3
    const cmd1 = 'curl -fsSL https://raw.githubusercontent.com/TyrantLucifer/axon/main/scripts/install.sh | bash';
    const cmd2 = 'npm i -g @tyrantlucifer/axon-cli';

    const p1 = invLerp(BAR_MS, BAR_MS * 1.92, localMs);
    document.getElementById('s6-cmd-1').textContent = typeSlice(cmd1, p1);
    document.getElementById('s6-cur-1').style.opacity = p1 > 0 && p1 < 1 ? '1' : '0';

    const cmd2Wrap = document.getElementById('s6-cmd-2-wrap');
    cmd2Wrap.style.opacity = localMs >= BAR_MS * 2 ? '1' : '0';
    const p2 = invLerp(BAR_MS * 2, BAR_MS * 2.55, localMs);
    document.getElementById('s6-cmd-2').textContent = typeSlice(cmd2, p2);
    document.getElementById('s6-cur-2').style.opacity = p2 > 0 && p2 < 1 ? '1' : '0';

    // Badges slam on Bar 3 Beat 3
    const bdp = easeOutBack(invLerp(BEAT_MS * 10, BEAT_MS * 10 + 300, localMs));
    badges.style.opacity = clamp(invLerp(BEAT_MS * 10, BEAT_MS * 10 + 140, localMs), 0, 1).toFixed(3);
    badges.style.transform = `translateY(${((1 - clamp(bdp, 0, 1)) * 22).toFixed(1)}px) scale(${(1 + audio.punch * 0.02).toFixed(4)})`;

    const up = easeOutCubic(invLerp(BEAT_MS * 11, BEAT_MS * 11 + 260, localMs));
    url.style.opacity = up.toFixed(3);
  }

  // =========================================================================
  // Master Deterministic Beat-Locked Renderer (0ms .. 48000ms)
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

    let activeIdx = SCENES.length - 1;
    for (let i = 0; i < SCENES.length; i++) {
      if (t >= SCENES[i].start && t < SCENES[i].end) {
        activeIdx = i;
        break;
      }
    }

    const audio = sampleAudio(t);
    drawBackground(t, activeIdx, audio);

    // Beat-drop flash overlay
    if (beatFlash) {
      beatFlash.style.opacity = (audio.dropImpact * 0.72).toFixed(3);
    }

    // Snappy 120ms kinetic whip-cut transitions locked to Bar 1 downbeats!
    const cutMs = 120;
    for (let i = 0; i < SCENES.length; i++) {
      const sc = SCENES[i];
      const el = sceneEls[i];
      const visible = t >= sc.start - 20 && t <= sc.end + cutMs;
      if (!visible) {
        el.style.opacity = '0';
        el.style.visibility = 'hidden';
        continue;
      }

      const fadeIn = i === 0 ? easeOutCubic(invLerp(0, 200, t)) : easeOutQuint(invLerp(sc.start, sc.start + cutMs, t));
      const fadeOut = i === SCENES.length - 1 ? 1 : 1 - easeInOutCubic(invLerp(sc.end - cutMs, sc.end, t));
      const opacity = clamp(Math.min(fadeIn, fadeOut), 0, 1);

      el.style.visibility = opacity > 0.005 ? 'visible' : 'hidden';
      el.style.opacity = opacity.toFixed(3);

      // Camera punch-zoom on drops & beat cuts!
      const dropZoom = 1 + audio.dropImpact * 0.032 + (i > 0 ? audio.punch * 0.008 : 0);
      const enterScale = lerp(0.955, 1, fadeIn);
      el.style.transform = `scale(${(enterScale * dropZoom).toFixed(4)})`;

      const localMs = Math.max(0, t - sc.start);
      if (i === 0) renderScene1(localMs, audio);
      else if (i === 1) renderScene2(localMs, audio);
      else if (i === 2) renderScene3(localMs, audio);
      else if (i === 3) renderScene4(localMs, audio);
      else if (i === 4) renderScene5(localMs, audio);
      else if (i === 5) renderScene6(localMs, audio);
    }

    const curScene = SCENES[activeIdx];
    hudChapter.textContent = curScene.code;
    hudChapterName.textContent = curScene.name[state.lang];
    hudTime.textContent = formatTime(t);
    stageProgressFill.style.width = `${((t / DURATION_MS) * 100).toFixed(3)}%`;

    if (!RENDER_MODE) {
      scrubber.value = String(Math.round(t));
      const sec = Math.floor(t / 1000);
      dockTime.textContent = `00:${String(sec).padStart(2, '0')} / 00:48`;
      markerBtns.forEach((b, idx) => b.classList.toggle('active', idx === activeIdx));
    }
  }

  // =========================================================================
  // Real MP3 Audio Sync & Interactive Web Player Controls
  // =========================================================================

  function syncAudioToTime(ms, shouldPlay) {
    if (RENDER_MODE || !bgmAudio) return;
    bgmAudio.muted = !state.soundEnabled;
    const targetSec = clamp(ms / 1000, 0, DURATION_MS / 1000);
    if (Math.abs(bgmAudio.currentTime - targetSec) > 0.08) {
      try { bgmAudio.currentTime = targetSec; } catch (_) {}
    }
    if (shouldPlay && state.soundEnabled) {
      const p = bgmAudio.play();
      if (p && typeof p.then === 'function') {
        p.then(() => {
          if (unmutePill) unmutePill.style.display = 'none';
        }).catch(() => {
          // Autoplay policy blocked before first user tap — show clear 1-tap unlock button!
          if (unmutePill) unmutePill.style.display = 'inline-flex';
        });
      }
    } else {
      bgmAudio.pause();
      if (unmutePill && !state.soundEnabled) unmutePill.style.display = 'none';
    }
  }

  function setPlaying(next) {
    state.playing = next;
    iconPlay.style.display = next ? 'none' : 'block';
    iconPause.style.display = next ? 'block' : 'none';
    if (next) {
      if (state.timeMs >= DURATION_MS - 30) state.timeMs = 0;
      state.lastFrameTs = performance.now();
      syncAudioToTime(state.timeMs, true);
    } else {
      syncAudioToTime(state.timeMs, false);
    }
  }

  function tick(now) {
    if (!RENDER_MODE && state.playing) {
      let nextTime;
      if (bgmAudio && state.soundEnabled && !bgmAudio.paused && !bgmAudio.ended && bgmAudio.readyState >= 2) {
        // Lock visual clock directly to hardware audio clock (zero drift!)
        nextTime = bgmAudio.currentTime * 1000;
        state.lastFrameTs = now;
      } else {
        const dt = Math.min(80, now - (state.lastFrameTs || now));
        state.lastFrameTs = now;
        nextTime = state.timeMs + dt;
      }

      if (nextTime >= DURATION_MS) {
        renderAt(DURATION_MS);
        setPlaying(false);
      } else {
        renderAt(nextTime);
      }
    }
    if (!RENDER_MODE) requestAnimationFrame(tick);
  }

  if (!RENDER_MODE) {
    btnPlay.addEventListener('click', () => setPlaying(!state.playing));
    btnRestart.addEventListener('click', () => {
      renderAt(0);
      syncAudioToTime(0, true);
      setPlaying(true);
    });

    scrubber.addEventListener('input', (e) => {
      const ms = Number(e.target.value);
      renderAt(ms);
      syncAudioToTime(ms, state.playing);
    });

    markerBtns.forEach((btn) => {
      btn.addEventListener('click', () => {
        const ms = Number(btn.dataset.jump);
        renderAt(ms);
        syncAudioToTime(ms, true);
        setPlaying(true);
      });
    });

    langBtns.forEach((btn) => btn.addEventListener('click', () => applyLang(btn.dataset.langBtn)));
    ratioBtns.forEach((btn) => btn.addEventListener('click', () => applyRatio(btn.dataset.ratioBtn)));

    btnAudio.addEventListener('click', () => {
      state.soundEnabled = !state.soundEnabled;
      btnAudio.classList.toggle('active', state.soundEnabled);
      btnAudio.querySelector('.audio-icon-on').style.display = state.soundEnabled ? 'block' : 'none';
      btnAudio.querySelector('.audio-icon-off').style.display = state.soundEnabled ? 'none' : 'block';
      syncAudioToTime(state.timeMs, state.playing);
    });

    if (unmutePill) {
      unmutePill.addEventListener('click', (e) => {
        e.stopPropagation();
        state.soundEnabled = true;
        btnAudio.classList.add('active');
        btnAudio.querySelector('.audio-icon-on').style.display = 'block';
        btnAudio.querySelector('.audio-icon-off').style.display = 'none';
        unmutePill.style.display = 'none';
        renderAt(0);
        syncAudioToTime(0, true);
        setPlaying(true);
      });
    }

    // Unlock browser autoplay audio cleanly on first click anywhere on stage
    stageFrame.addEventListener('click', () => {
      if (state.playing && state.soundEnabled && bgmAudio && bgmAudio.paused) {
        syncAudioToTime(state.timeMs, true);
      } else {
        setPlaying(!state.playing);
      }
    });

    btnFullscreen.addEventListener('click', () => {
      if (!document.fullscreenElement) document.documentElement.requestFullscreen?.();
      else document.exitFullscreen?.();
    });

    window.addEventListener('keydown', (e) => {
      if (e.code === 'Space') {
        e.preventDefault();
        setPlaying(!state.playing);
      } else if (e.key === 'r' || e.key === 'R') {
        renderAt(0);
        syncAudioToTime(0, true);
        setPlaying(true);
      } else if (e.key === 'ArrowRight') {
        const ms = clamp(state.timeMs + BAR_MS, 0, DURATION_MS);
        renderAt(ms);
        syncAudioToTime(ms, state.playing);
      } else if (e.key === 'ArrowLeft') {
        const ms = clamp(state.timeMs - BAR_MS, 0, DURATION_MS);
        renderAt(ms);
        syncAudioToTime(ms, state.playing);
      }
    });

    window.addEventListener('resize', fitStageToViewport);
  }

  window.__PROMO__ = {
    durationMs: DURATION_MS,
    bpm: AUDIO_DATA.bpm,
    sceneCuts: CUTS,
    seek(ms) {
      state.playing = false;
      renderAt(ms);
    },
    setLang(lang) { applyLang(lang); },
    setRatio(ratio) { applyRatio(ratio); },
    getState() { return { lang: state.lang, ratio: state.ratio, timeMs: state.timeMs }; },
  };

  applyLang(state.lang);
  applyRatio(state.ratio);
  renderAt(0);
  if (!RENDER_MODE) {
    setPlaying(true);
    requestAnimationFrame(tick);
  }
})();
