import { spawn, spawnSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
export const WEB_DIR = path.resolve(__dirname, '..');
export const REPO_DIR = path.resolve(WEB_DIR, '..');
export const SCREENSHOT_DIR = path.join(WEB_DIR, 'test-results', 't09-screenshots');
export const T10_SCREENSHOT_DIR = path.join(WEB_DIR, 'test-results', 't10-screenshots');
export const T11_SCREENSHOT_DIR = path.join(WEB_DIR, 'test-results', 't11-screenshots');

function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      if (!addr || typeof addr === 'string') {
        srv.close();
        reject(new Error('Failed to get free port'));
        return;
      }
      const port = addr.port;
      srv.close(() => resolve(port));
    });
    srv.on('error', reject);
  });
}

function resolveGoBinary() {
  const localGo = process.env.LOCALAPPDATA
    ? path.join(process.env.LOCALAPPDATA, 'Programs', 'go', 'bin', 'go.exe')
    : '';
  if (localGo && fs.existsSync(localGo)) return localGo;
  return 'go';
}

export function prepareTestEnv() {
  fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
  const tempRootDir = fs.mkdtempSync(path.join(os.tmpdir(), 'onno-t09-e2e-'));
  const ext = process.platform === 'win32' ? '.exe' : '';
  const binPath = path.join(tempRootDir, `onno${ext}`);

  const goBin = resolveGoBinary();
  const res = spawnSync(goBin, ['build', '-o', binPath, './cmd/onno'], {
    cwd: REPO_DIR,
    encoding: 'utf8',
  });
  if (res.status !== 0) {
    throw new Error(`go build failed:\n${res.stdout}\n${res.stderr}`);
  }
  return { tempRootDir, binPath };
}

export function cleanupDir(dir) {
  if (!dir) return;
  try {
    fs.rmSync(dir, { recursive: true, force: true });
  } catch {
    // ignore cleanup errors on Windows
  }
}

export function writeFileInDir(dir, name, content) {
  const full = path.join(dir, name);
  fs.writeFileSync(full, content, 'utf8');
  return full;
}

export function screenshotPath(name) {
  return path.join(SCREENSHOT_DIR, name);
}

export function t10ScreenshotPath(name) {
  fs.mkdirSync(T10_SCREENSHOT_DIR, { recursive: true });
  return path.join(T10_SCREENSHOT_DIR, name);
}

export function t11ScreenshotPath(name) {
  fs.mkdirSync(T11_SCREENSHOT_DIR, { recursive: true });
  return path.join(T11_SCREENSHOT_DIR, name);
}

export async function apiUploadText(hubUrl, bearerToken, filePath, content, expectedRevision) {
  const buf = Buffer.from(content, 'utf8');
  const sha = crypto.createHash('sha256').update(buf).digest('hex');
  const headers = {
    Authorization: `Bearer ${bearerToken}`,
    'Content-Type': 'application/json',
  };

  const initBody = {
    path: filePath,
    total_size: buf.length,
    client_mode: 'api',
    chunk_hashes: buf.length === 0 ? [] : [sha],
  };
  if (expectedRevision !== undefined) {
    initBody.expected_revision = expectedRevision;
  }

  const initRes = await fetch(`${hubUrl}/api/v1/uploads`, {
    method: 'POST',
    headers,
    body: JSON.stringify(initBody),
  });
  if (!initRes.ok) {
    throw new Error(`initUpload failed (${initRes.status}): ${await initRes.text()}`);
  }
  const initData = await initRes.json();

  if ((initData.missing_chunks ?? []).includes(0)) {
    const putRes = await fetch(
      `${hubUrl}/api/v1/uploads/${encodeURIComponent(initData.upload_id)}/chunks/0`,
      {
        method: 'PUT',
        headers: {
          Authorization: `Bearer ${bearerToken}`,
          'Content-Type': 'application/octet-stream',
          'X-Chunk-SHA256': sha,
        },
        body: buf,
      },
    );
    if (!putRes.ok) {
      throw new Error(`putChunk failed (${putRes.status}): ${await putRes.text()}`);
    }
  }

  const commitRes = await fetch(
    `${hubUrl}/api/v1/uploads/${encodeURIComponent(initData.upload_id)}/commit`,
    {
      method: 'POST',
      headers,
      body: JSON.stringify({}),
    },
  );
  if (!commitRes.ok) {
    throw new Error(`commitUpload failed (${commitRes.status}): ${await commitRes.text()}`);
  }
  return await commitRes.json();
}

export async function apiDeleteFile(hubUrl, bearerToken, filePath) {
  const res = await fetch(`${hubUrl}/api/v1/files`, {
    method: 'DELETE',
    headers: {
      Authorization: `Bearer ${bearerToken}`,
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({ path: filePath }),
  });
  if (!res.ok) {
    throw new Error(`deleteFile failed (${res.status}): ${await res.text()}`);
  }
}

export async function startHub(binPath, tempRootDir) {
  const dataDir = fs.mkdtempSync(path.join(tempRootDir, 'hub-data-'));
  const port = await getFreePort();
  const listenAddr = `127.0.0.1:${port}`;
  const url = `http://${listenAddr}`;

  const child = spawn(
    binPath,
    ['hub', '--listen', listenAddr, '--data-dir', dataDir, '--allow-insecure-http'],
    {
      cwd: REPO_DIR,
      stdio: ['ignore', 'pipe', 'pipe'],
    },
  );

  let stdoutBuf = '';
  let stderrBuf = '';
  const setupCode = await new Promise((resolve, reject) => {
    const timeout = setTimeout(() => {
      reject(
        new Error(
          `Timed out waiting for setup code.\nstdout: ${stdoutBuf}\nstderr: ${stderrBuf}`,
        ),
      );
    }, 15_000);

    child.stdout?.on('data', (chunk) => {
      stdoutBuf += chunk.toString('utf8');
      const m = stdoutBuf.match(/One-time setup code:\s*(\S+)/);
      if (m) {
        clearTimeout(timeout);
        resolve(m[1]);
      }
    });
    child.stderr?.on('data', (chunk) => {
      stderrBuf += chunk.toString('utf8');
    });
    child.on('exit', (code) => {
      clearTimeout(timeout);
      reject(new Error(`Hub exited early (${code}).\nstdout: ${stdoutBuf}\nstderr: ${stderrBuf}`));
    });
  });

  const deadline = Date.now() + 15_000;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${url}/api/v1/health`);
      if (res.ok) break;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 150));
  }

  return {
    url,
    setupCode,
    stop: async () => {
      if (!child.killed) {
        child.kill('SIGTERM');
        await new Promise((r) => setTimeout(r, 250));
        if (!child.killed) child.kill('SIGKILL');
      }
    },
  };
}
