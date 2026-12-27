import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import net from 'node:net';

async function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = typeof addr === 'object' && addr ? addr.port : 0;
      srv.close(() => resolve(port));
    });
    srv.on('error', reject);
  });
}

async function waitForHealth(url, timeoutMs = 15000) {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    try {
      const res = await fetch(`${url}/api/v1/health`);
      if (res.ok) return;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 200));
  }
  throw new Error(`Hub did not become healthy at ${url}`);
}

export async function startPnPHub() {
  const repoRoot = path.resolve(process.cwd(), '..');
  const onnoBin = path.join(repoRoot, 'bin', process.platform === 'win32' ? 'onno.exe' : 'onno');
  const shotDir = process.env.ONNO_SCREENSHOT_DIR || path.join(os.tmpdir(), 'onno-pnp-shots');
  fs.mkdirSync(shotDir, { recursive: true });

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'onno-pnp-e2e-'));
  const dataDir = path.join(tmpDir, 'data');
  const cfgPath = path.join(tmpDir, 'client.json');
  const syncDir = path.join(tmpDir, 'sync');
  const port = await getFreePort();
  const hubURL = `http://127.0.0.1:${port}`;

  execFileSync(onnoBin, [
    'setup',
    '--data-dir',
    dataDir,
    '--listen',
    `127.0.0.1:${port}`,
    '--config',
    cfgPath,
    '--sync-dir',
    syncDir,
    '--no-open',
    '--no-service',
    '--no-start',
  ]);

  const hubProc = spawn(onnoBin, [
    'hub',
    '--listen',
    `127.0.0.1:${port}`,
    '--data-dir',
    dataDir,
    '--local-http',
  ]);
  await waitForHealth(hubURL);

  return {
    hubURL,
    shotPath: (name) => path.join(shotDir, name),
    mintOpenURL: () =>
      execFileSync(onnoBin, ['open', '--config', cfgPath, '--no-browser'], {
        encoding: 'utf8',
      }).trim(),
    stop: async () => {
      const exitPromise = new Promise((resolve) => hubProc.once('exit', () => resolve()));
      hubProc.kill();
      await Promise.race([exitPromise, new Promise((r) => setTimeout(r, 3000))]);
      try {
        fs.rmSync(tmpDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
      } catch {
        // ignore Windows temp cleanup races
      }
    },
  };
}
