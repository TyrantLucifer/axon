#!/usr/bin/env node
/**
 * Deterministic Beat-Synced Headless Video Exporter for Axon Launch Film (site/promo.html)
 *
 * Drives window.__PROMO__.seek(timeMs) frame-by-frame in headless Chromium,
 * muxes the real beat-locked audio track (site/promo-bgm.mp3 or --audio=<file>),
 * and encodes a crisp H.264/AAC MP4 (or VP8 WebM fallback) via ffmpeg.
 *
 * Usage:
 *   node scripts/render_promo_video.mjs --lang=zh --ratio=16:9 --fps=30
 *   node scripts/render_promo_video.mjs --lang=zh --ratio=9:16 --fps=30
 *   node scripts/render_promo_video.mjs --lang=en --ratio=16:9 --fps=30
 *   node scripts/render_promo_video.mjs --lang=zh --ratio=16:9 --audio=/path/to/bgm.mp3
 *   node scripts/render_promo_video.mjs --lang=zh --ratio=16:9 --keyframes-only
 */

import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import http from 'node:http';
import { createRequire } from 'node:module';
import { spawn, spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const REPO_ROOT = path.resolve(__dirname, '..');
const SITE_DIR = path.join(REPO_ROOT, 'site');
const DEFAULT_AUDIO = path.join(SITE_DIR, 'promo-bgm.mp3');

function parseArgs(argv) {
  const opts = {
    lang: 'zh',
    ratio: '16:9',
    fps: 30,
    out: '',
    audioFile: DEFAULT_AUDIO,
    keyframesOnly: false,
    noAudio: false,
    crf: 18,
  };
  for (const arg of argv.slice(2)) {
    if (arg.startsWith('--lang=')) opts.lang = arg.slice(7) === 'en' ? 'en' : 'zh';
    else if (arg.startsWith('--ratio=')) opts.ratio = arg.slice(8) === '9:16' ? '9:16' : '16:9';
    else if (arg.startsWith('--fps=')) opts.fps = Math.max(10, Math.min(60, Number(arg.slice(6)) || 30));
    else if (arg.startsWith('--out=')) opts.out = arg.slice(6);
    else if (arg.startsWith('--audio=')) opts.audioFile = arg.slice(8);
    else if (arg.startsWith('--crf=')) opts.crf = Math.max(10, Math.min(30, Number(arg.slice(6)) || 18));
    else if (arg === '--keyframes-only') opts.keyframesOnly = true;
    else if (arg === '--no-audio') opts.noAudio = true;
  }
  const ratioSlug = opts.ratio === '9:16' ? '9x16' : '16x9';
  if (!opts.out) {
    opts.out = path.join(REPO_ROOT, 'dist', 'promo', `axon-launch-${opts.lang}-${ratioSlug}.mp4`);
  } else if (!path.isAbsolute(opts.out)) {
    opts.out = path.resolve(REPO_ROOT, opts.out);
  }
  if (opts.audioFile && !path.isAbsolute(opts.audioFile)) {
    opts.audioFile = path.resolve(REPO_ROOT, opts.audioFile);
  }
  return opts;
}

function loadPlaywright() {
  const candidates = [
    process.env.PLAYWRIGHT_PATH,
    path.join(REPO_ROOT, 'web', 'node_modules', 'playwright-core'),
    path.join(REPO_ROOT, 'web', 'node_modules', 'playwright'),
    path.join(REPO_ROOT, 'node_modules', 'playwright-core'),
  ].filter(Boolean);

  const req = createRequire(import.meta.url);
  for (const candidate of candidates) {
    if (fs.existsSync(candidate)) return req(candidate);
  }
  return req('playwright-core');
}

function findChromiumExecutable() {
  if (process.env.CHROMIUM_BIN && fs.existsSync(process.env.CHROMIUM_BIN)) {
    return process.env.CHROMIUM_BIN;
  }
  const cacheDir = path.join(os.homedir(), '.cache', 'ms-playwright');
  if (fs.existsSync(cacheDir)) {
    const dirs = fs.readdirSync(cacheDir).filter((d) => d.startsWith('chromium-')).sort().reverse();
    for (const d of dirs) {
      for (const rel of ['chrome-linux64/chrome', 'chrome-linux/chrome', 'chrome-mac/Chromium.app/Contents/MacOS/Chromium']) {
        const p = path.join(cacheDir, d, rel);
        if (fs.existsSync(p)) return p;
      }
    }
  }
  for (const p of ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome']) {
    if (fs.existsSync(p)) return p;
  }
  return undefined;
}

function findFfmpeg() {
  const candidates = [process.env.FFMPEG_BIN].filter(Boolean);
  const which = spawnSync('which', ['ffmpeg'], { encoding: 'utf8' });
  if (which.status === 0 && which.stdout.trim()) candidates.push(which.stdout.trim());
  const cacheDir = path.join(os.homedir(), '.cache', 'ms-playwright');
  if (fs.existsSync(cacheDir)) {
    const dirs = fs.readdirSync(cacheDir).filter((d) => d.startsWith('ffmpeg-')).sort().reverse();
    for (const d of dirs) {
      const p = path.join(cacheDir, d, 'ffmpeg-linux');
      if (fs.existsSync(p)) candidates.push(p);
    }
  }
  for (const bin of candidates) {
    if (bin && fs.existsSync(bin)) {
      const enc = spawnSync(bin, ['-encoders'], { encoding: 'utf8' });
      const out = `${enc.stdout || ''}\n${enc.stderr || ''}`;
      return { bin, hasH264: /\blibx264\b/.test(out), hasAAC: /\baac\b/.test(out) };
    }
  }
  throw new Error('ffmpeg binary not found. Set FFMPEG_BIN or install ffmpeg.');
}

function startStaticServer(rootDir) {
  const MIME = {
    '.html': 'text/html; charset=utf-8',
    '.css': 'text/css; charset=utf-8',
    '.js': 'application/javascript; charset=utf-8',
    '.svg': 'image/svg+xml',
    '.png': 'image/png',
    '.mp3': 'audio/mpeg',
    '.json': 'application/json',
  };
  return new Promise((resolve) => {
    const server = http.createServer((req, res) => {
      const cleanUrl = (req.url || '/').split('?')[0];
      const relPath = cleanUrl === '/' ? 'promo.html' : cleanUrl.replace(/^\/+/, '');
      const fullPath = path.join(rootDir, relPath);
      if (!fullPath.startsWith(rootDir) || !fs.existsSync(fullPath)) {
        res.writeHead(404);
        res.end('Not Found');
        return;
      }
      const ext = path.extname(fullPath);
      res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' });
      fs.createReadStream(fullPath).pipe(res);
    });
    server.listen(0, '127.0.0.1', () => {
      const addr = server.address();
      resolve({ server, port: addr.port });
    });
  });
}

async function main() {
  const opts = parseArgs(process.argv);
  const width = opts.ratio === '9:16' ? 1080 : 1920;
  const height = opts.ratio === '9:16' ? 1920 : 1080;

  const playwright = loadPlaywright();
  const executablePath = findChromiumExecutable();
  const { server, port } = await startStaticServer(SITE_DIR);

  const url = `http://127.0.0.1:${port}/promo.html?render=1&lang=${opts.lang}&ratio=${encodeURIComponent(opts.ratio)}`;
  console.log(`[promo-render] Launching Chromium (${width}x${height}, lang=${opts.lang}, ratio=${opts.ratio})`);

  const browser = await playwright.chromium.launch({
    headless: true,
    executablePath,
    args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage', '--font-render-hinting=none'],
  });

  try {
    const context = await browser.newContext({ viewport: { width, height }, deviceScaleFactor: 1 });
    const page = await context.newPage();

    await page.route('**/*', (route) => {
      const reqUrl = route.request().url();
      if (reqUrl.startsWith(`http://127.0.0.1:${port}/`) || reqUrl.startsWith('data:')) {
        return route.continue();
      }
      return route.abort();
    });

    await page.goto(url, { waitUntil: 'domcontentloaded' });
    await page.waitForFunction(() => Boolean(window.__PROMO__));
    const durationMs = await page.evaluate(() => window.__PROMO__.durationMs);

    if (opts.keyframesOnly) {
      const ratioSlug = opts.ratio === '9:16' ? '9x16' : '16x9';
      const kfDir = path.join(REPO_ROOT, 'dist', 'promo', `keyframes-${opts.lang}-${ratioSlug}`);
      fs.mkdirSync(kfDir, { recursive: true });
      const samples = [
        { name: '01-chaos.png', ms: 4200 },
        { name: '02-engines-drop.png', ms: 12200 },
        { name: '03-switch.png', ms: 22400 },
        { name: '04-onememory.png', ms: 30200 },
        { name: '05-nodemesh.png', ms: 38200 },
        { name: '06-launch.png', ms: 46200 },
      ];
      for (const s of samples) {
        await page.evaluate((ms) => window.__PROMO__.seek(ms), s.ms);
        const outFile = path.join(kfDir, s.name);
        await page.screenshot({ path: outFile, type: 'png' });
        console.log(`[promo-render] Keyframe saved: ${outFile}`);
      }
      return;
    }

    const ff = findFfmpeg();
    let outPath = opts.out;
    if (!ff.hasH264 && outPath.endsWith('.mp4')) {
      outPath = outPath.replace(/\.mp4$/, '.webm');
      console.warn(`[promo-render] libx264 unavailable in ${ff.bin}; falling back to WebM: ${outPath}`);
    }
    fs.mkdirSync(path.dirname(outPath), { recursive: true });

    const useAudio = !opts.noAudio && opts.audioFile && fs.existsSync(opts.audioFile) && ff.hasH264 && ff.hasAAC;
    if (useAudio) {
      console.log(`[promo-render] Using beat-synced BGM: ${opts.audioFile}`);
    }

    const totalFrames = Math.ceil((durationMs / 1000) * opts.fps);
    const ffArgs = [
      '-y',
      '-f', 'image2pipe',
      '-vcodec', 'mjpeg',
      '-r', String(opts.fps),
      '-i', '-',
    ];
    if (useAudio) {
      ffArgs.push('-i', opts.audioFile);
    }
    if (ff.hasH264) {
      ffArgs.push(
        '-c:v', 'libx264',
        '-profile:v', 'main',
        '-level', '4.1',
        '-preset', 'medium',
        '-crf', String(opts.crf),
        '-maxrate', '4200k',
        '-bufsize', '8400k',
        '-pix_fmt', 'yuv420p',
        '-movflags', '+faststart'
      );
      if (useAudio) {
        ffArgs.push('-c:a', 'aac', '-strict', '-2', '-ar', '44100', '-ac', '2', '-b:a', '192k', '-shortest');
      }
    } else {
      ffArgs.push('-c:v', 'libvpx', '-b:v', '5M', '-deadline', 'good');
    }
    ffArgs.push(outPath);

    console.log(`[promo-render] Encoding ${totalFrames} frames @ ${opts.fps}fps -> ${outPath}`);
    const ffProc = spawn(ff.bin, ffArgs, { stdio: ['pipe', 'ignore', 'pipe'] });
    let ffErr = '';
    ffProc.stderr.on('data', (chunk) => { ffErr += chunk.toString(); });
    ffProc.stdin.on('error', () => {});

    const startTs = Date.now();
    for (let f = 0; f < totalFrames; f++) {
      const ms = Math.min(durationMs, (f / opts.fps) * 1000);
      await page.evaluate((t) => window.__PROMO__.seek(t), ms);
      const buf = await page.screenshot({ type: 'jpeg', quality: 95 });
      if (!ffProc.stdin.write(buf)) {
        await new Promise((resolve) => ffProc.stdin.once('drain', resolve));
      }
      if ((f + 1) % 144 === 0 || f === totalFrames - 1) {
        const pct = (((f + 1) / totalFrames) * 100).toFixed(0);
        const elapsed = ((Date.now() - startTs) / 1000).toFixed(1);
        console.log(`[promo-render] Progress: ${f + 1}/${totalFrames} (${pct}%) — ${elapsed}s`);
      }
    }

    ffProc.stdin.end();
    const exitCode = await new Promise((resolve) => ffProc.on('close', resolve));
    if (exitCode !== 0) {
      throw new Error(`ffmpeg failed (code ${exitCode}):\n${ffErr.slice(-1500)}`);
    }

    const stat = fs.statSync(outPath);
    console.log(`[promo-render] Done! Output: ${outPath} (${(stat.size / (1024 * 1024)).toFixed(2)} MB)`);
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch((err) => {
  console.error('[promo-render] ERROR:', err);
  process.exit(1);
});
