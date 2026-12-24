#!/usr/bin/env node
/**
 * Deterministic Headless Video Exporter for Axon Launch Film (site/promo.html)
 *
 * Drives window.__PROMO__.seek(timeMs) frame-by-frame in headless Chromium,
 * synthesizes a synced 50s stereo cinematic electronic audio bed (WAV),
 * and encodes a crisp H.264/AAC MP4 (or VP8 WebM fallback) via ffmpeg.
 *
 * Usage:
 *   node scripts/render_promo_video.mjs --lang=zh --ratio=16:9 --fps=30
 *   node scripts/render_promo_video.mjs --lang=en --ratio=9:16 --fps=30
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

function parseArgs(argv) {
  const opts = {
    lang: 'zh',
    ratio: '16:9',
    fps: 30,
    out: '',
    keyframesOnly: false,
    audio: true,
    crf: 18,
  };
  for (const arg of argv.slice(2)) {
    if (arg.startsWith('--lang=')) opts.lang = arg.slice(7) === 'en' ? 'en' : 'zh';
    else if (arg.startsWith('--ratio=')) opts.ratio = arg.slice(8) === '9:16' ? '9:16' : '16:9';
    else if (arg.startsWith('--fps=')) opts.fps = Math.max(10, Math.min(60, Number(arg.slice(6)) || 30));
    else if (arg.startsWith('--out=')) opts.out = arg.slice(6);
    else if (arg.startsWith('--crf=')) opts.crf = Math.max(10, Math.min(30, Number(arg.slice(6)) || 18));
    else if (arg === '--keyframes-only') opts.keyframesOnly = true;
    else if (arg === '--no-audio') opts.audio = false;
  }
  const ratioSlug = opts.ratio === '9:16' ? '9x16' : '16x9';
  if (!opts.out) {
    opts.out = path.join(REPO_ROOT, 'dist', 'promo', `axon-launch-${opts.lang}-${ratioSlug}.mp4`);
  } else if (!path.isAbsolute(opts.out)) {
    opts.out = path.resolve(REPO_ROOT, opts.out);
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
    if (fs.existsSync(candidate)) {
      return req(candidate);
    }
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
  if (which.status === 0 && which.stdout.trim()) {
    candidates.push(which.stdout.trim());
  }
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
      return {
        bin,
        hasH264: /\blibx264\b/.test(out),
        hasAAC: /\baac\b/.test(out),
      };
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

/**
 * Pure Node.js DSP: Generates a clean, ambient cinematic electronic soundtrack
 * (48kHz 16-bit Stereo WAV) synced to the 6-scene Axon storyboard.
 */
function generateSoundtrackWav(wavPath, durationSec = 50) {
  const sampleRate = 48000;
  const numSamples = Math.floor(sampleRate * durationSec);
  const numChannels = 2;
  const bytesPerSample = 2;
  const dataSize = numSamples * numChannels * bytesPerSample;
  const buf = Buffer.alloc(44 + dataSize);

  // WAV Header
  buf.write('RIFF', 0);
  buf.writeUInt32LE(36 + dataSize, 4);
  buf.write('WAVE', 8);
  buf.write('fmt ', 12);
  buf.writeUInt32LE(16, 16);
  buf.writeUInt16LE(1, 20); // PCM
  buf.writeUInt16LE(numChannels, 22);
  buf.writeUInt32LE(sampleRate, 24);
  buf.writeUInt32LE(sampleRate * numChannels * bytesPerSample, 28);
  buf.writeUInt16LE(numChannels * bytesPerSample, 32);
  buf.writeUInt16LE(16, 34);
  buf.write('data', 36);
  buf.writeUInt32LE(dataSize, 40);

  // Musical chord progression per scene (Hz: bass, pad1, pad2, pad3)
  const chords = [
    { start: 0,  end: 7,  bass: 65.41, notes: [196.0, 233.08, 293.66], energy: 0.55 }, // S1 Gm/C tension
    { start: 7,  end: 16, bass: 65.41, notes: [261.63, 329.63, 392.0], energy: 0.80 }, // S2 Cmaj open
    { start: 16, end: 26, bass: 73.42, notes: [293.66, 349.23, 440.0], energy: 0.85 }, // S3 Dm9 motion
    { start: 26, end: 35, bass: 87.31, notes: [261.63, 349.23, 440.0], energy: 0.90 }, // S4 Fmaj7 lift
    { start: 35, end: 43, bass: 98.00, notes: [293.66, 392.00, 493.88], energy: 0.92 }, // S5 G6 drive
    { start: 43, end: 50, bass: 65.41, notes: [261.63, 392.00, 523.25], energy: 0.95 }, // S6 Cmaj resolve
  ];

  // Key transition & UI chime cue points (seconds)
  const chimes = [
    { at: 5.4,  f1: 140, f2: 520, dur: 0.9,  amp: 0.16 }, // Implosion swell
    { at: 7.0,  f1: 523.25, f2: 523.25, dur: 0.65, amp: 0.12 }, // Scene 2 bloom
    { at: 16.0, f1: 587.33, f2: 659.25, dur: 0.55, amp: 0.11 }, // Scene 3 entry
    { at: 22.6, f1: 523.25, f2: 783.99, dur: 0.50, amp: 0.14 }, // /switch codex magic
    { at: 26.0, f1: 659.25, f2: 880.00, dur: 0.55, amp: 0.11 }, // Scene 4 entry
    { at: 31.2, f1: 783.99, f2: 1046.5, dur: 0.45, amp: 0.10 }, // Fan-in consensus
    { at: 35.0, f1: 587.33, f2: 783.99, dur: 0.55, amp: 0.11 }, // Scene 5 entry
    { at: 43.0, f1: 523.25, f2: 1046.5, dur: 1.15, amp: 0.15 }, // Scene 6 finale resolve
  ];

  const arpStepSec = 0.25; // 120 BPM 8th-note pulse

  for (let i = 0; i < numSamples; i++) {
    const t = i / sampleRate;
    let chord = chords[chords.length - 1];
    for (const c of chords) {
      if (t >= c.start && t < c.end) {
        chord = c;
        break;
      }
    }

    // Master fade in / fade out
    const envIn = Math.min(1, t / 1.2);
    const envOut = Math.min(1, Math.max(0, (durationSec - t) / 2.2));
    const masterEnv = envIn * envOut;

    // Warm Sub-Bass + Subtle 120 BPM Pulse
    const beatPhase = (t % 0.5) / 0.5;
    const pulse = 0.72 + 0.28 * Math.exp(-beatPhase * 5.5);
    const bass = Math.sin(2 * Math.PI * chord.bass * t) * 0.22 * pulse;

    // Soft Detuned Stereo Pad
    let padL = 0;
    let padR = 0;
    for (let n = 0; n < chord.notes.length; n++) {
      const f = chord.notes[n];
      padL += Math.sin(2 * Math.PI * (f * 0.9985) * t + n) * 0.085;
      padR += Math.sin(2 * Math.PI * (f * 1.0015) * t + n * 1.3) * 0.085;
    }

    // Crisp Minimal Tech Arpeggio (active Scenes 2..5)
    let arpL = 0;
    let arpR = 0;
    if (t >= 7.0 && t < 44.5) {
      const stepIdx = Math.floor(t / arpStepSec);
      const local = t - stepIdx * arpStepSec;
      const arpEnv = Math.exp(-local * 14) * Math.min(1, local / 0.008);
      const noteFreq = chord.notes[stepIdx % chord.notes.length] * (stepIdx % 4 === 3 ? 2 : 1);
      const sig = (Math.sin(2 * Math.PI * noteFreq * t) + 0.25 * Math.sin(4 * Math.PI * noteFreq * t)) * arpEnv * 0.075;
      const pan = stepIdx % 2 === 0 ? 0.65 : 0.35;
      arpL = sig * pan;
      arpR = sig * (1 - pan);
    }

    // Synced Scene Cues & UI Chimes
    let sfx = 0;
    for (const c of chimes) {
      const dt = t - c.at;
      if (dt >= 0 && dt < c.dur) {
        const p = dt / c.dur;
        const env = Math.sin(Math.min(1, dt / 0.015) * Math.PI * 0.5) * Math.exp(-p * 4.2);
        const f = c.f1 + (c.f2 - c.f1) * p;
        sfx += Math.sin(2 * Math.PI * f * dt) * c.amp * env;
      }
    }

    const left = Math.tanh((bass + padL * chord.energy + arpL + sfx) * masterEnv);
    const right = Math.tanh((bass + padR * chord.energy + arpR + sfx) * masterEnv);

    const off = 44 + i * 4;
    buf.writeInt16LE(Math.max(-32767, Math.min(32767, Math.round(left * 30000))), off);
    buf.writeInt16LE(Math.max(-32767, Math.min(32767, Math.round(right * 30000))), off + 2);
  }

  fs.writeFileSync(wavPath, buf);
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
    const context = await browser.newContext({
      viewport: { width, height },
      deviceScaleFactor: 1,
    });
    const page = await context.newPage();

    // Block external Google Fonts requests so headless export is 100% instant & offline-deterministic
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
        { name: '01-chaos.png', ms: 3800 },
        { name: '02-engines.png', ms: 12000 },
        { name: '03-switch.png', ms: 24200 },
        { name: '04-onememory.png', ms: 32500 },
        { name: '05-nodemesh.png', ms: 41200 },
        { name: '06-launch.png', ms: 48800 },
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

    let tempWav = '';
    if (opts.audio && ff.hasH264 && ff.hasAAC) {
      tempWav = path.join(os.tmpdir(), `axon-promo-audio-${Date.now()}.wav`);
      console.log(`[promo-render] Synthesizing 50s stereo soundtrack...`);
      generateSoundtrackWav(tempWav, durationMs / 1000);
    }

    const totalFrames = Math.ceil((durationMs / 1000) * opts.fps);
    const ffArgs = [
      '-y',
      '-f', 'image2pipe',
      '-vcodec', 'mjpeg',
      '-r', String(opts.fps),
      '-i', '-',
    ];
    if (tempWav) {
      ffArgs.push('-i', tempWav);
    }
    if (ff.hasH264) {
      ffArgs.push(
        '-c:v', 'libx264',
        '-preset', 'medium',
        '-crf', String(opts.crf),
        '-pix_fmt', 'yuv420p',
        '-movflags', '+faststart'
      );
      if (tempWav) {
        ffArgs.push('-c:a', 'aac', '-strict', '-2', '-b:a', '192k', '-shortest');
      }
    } else {
      ffArgs.push('-c:v', 'libvpx', '-b:v', '5M', '-deadline', 'good');
    }
    ffArgs.push(outPath);

    console.log(`[promo-render] Encoding ${totalFrames} frames @ ${opts.fps}fps -> ${outPath}`);
    const ffProc = spawn(ff.bin, ffArgs, { stdio: ['pipe', 'ignore', 'pipe'] });
    let ffErr = '';
    ffProc.stderr.on('data', (chunk) => {
      ffErr += chunk.toString();
    });
    ffProc.stdin.on('error', () => {
      // Handled via exit code + ffErr reporting below
    });

    const startTs = Date.now();
    for (let f = 0; f < totalFrames; f++) {
      const ms = Math.min(durationMs, (f / opts.fps) * 1000);
      await page.evaluate((t) => window.__PROMO__.seek(t), ms);
      const buf = await page.screenshot({ type: 'jpeg', quality: 95 });
      if (!ffProc.stdin.write(buf)) {
        await new Promise((resolve) => ffProc.stdin.once('drain', resolve));
      }
      if ((f + 1) % 150 === 0 || f === totalFrames - 1) {
        const pct = (((f + 1) / totalFrames) * 100).toFixed(0);
        const elapsed = ((Date.now() - startTs) / 1000).toFixed(1);
        console.log(`[promo-render] Progress: ${f + 1}/${totalFrames} (${pct}%) — ${elapsed}s`);
      }
    }

    ffProc.stdin.end();
    const exitCode = await new Promise((resolve) => ffProc.on('close', resolve));
    if (tempWav && fs.existsSync(tempWav)) {
      fs.unlinkSync(tempWav);
    }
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
