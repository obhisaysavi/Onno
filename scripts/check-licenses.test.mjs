import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawnSync } from 'node:child_process';

const REPO_ROOT = path.resolve(import.meta.dirname, '..');
const CHECK_SCRIPT = path.join(REPO_ROOT, 'scripts', 'check-licenses.mjs');
const APACHE_LICENSE = fs.readFileSync(path.join(REPO_ROOT, 'LICENSE'), 'utf8');

function runCheck({ lockfile, goMod = 'module github.com/onno-drive/onno\n\ngo 1.23\n' }) {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'onno-license-test-'));
  try {
    fs.mkdirSync(path.join(tmpDir, 'web'), { recursive: true });
    fs.writeFileSync(path.join(tmpDir, 'LICENSE'), APACHE_LICENSE, 'utf8');
    fs.writeFileSync(path.join(tmpDir, 'go.mod'), goMod, 'utf8');
    fs.writeFileSync(
      path.join(tmpDir, 'web', 'package-lock.json'),
      JSON.stringify(lockfile),
      'utf8',
    );
    return spawnSync(process.execPath, [CHECK_SCRIPT], {
      cwd: tmpDir,
      encoding: 'utf8',
    });
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

test('rejects GPL-3.0 npm dependency', () => {
  const res = runCheck({
    lockfile: {
      packages: {
        '': { name: 'onno-web' },
        'node_modules/bad-gpl': { license: 'GPL-3.0' },
      },
    },
  });
  assert.notEqual(res.status, 0, `expected failure, got stdout=${res.stdout}`);
});

test('rejects AGPL-3.0-only npm dependency', () => {
  const res = runCheck({
    lockfile: {
      packages: {
        '': { name: 'onno-web' },
        'node_modules/bad-agpl': { license: 'AGPL-3.0-only' },
      },
    },
  });
  assert.notEqual(res.status, 0, `expected failure, got stdout=${res.stdout}`);
});

test('rejects GPLv3 npm dependency', () => {
  const res = runCheck({
    lockfile: {
      packages: {
        '': { name: 'onno-web' },
        'node_modules/bad-gplv3': { license: 'GPLv3' },
      },
    },
  });
  assert.notEqual(res.status, 0, `expected failure for GPLv3, got stdout=${res.stdout}`);
});

test('rejects LGPL-2.1 npm dependency', () => {
  const res = runCheck({
    lockfile: {
      packages: {
        '': { name: 'onno-web' },
        'node_modules/bad-lgpl': { license: 'LGPL-2.1' },
      },
    },
  });
  assert.notEqual(res.status, 0, `expected failure for LGPL-2.1, got stdout=${res.stdout}`);
});

test('allows WinFsp FLOSS exception', () => {
  const res = runCheck({
    lockfile: {
      packages: {
        '': { name: 'onno-web' },
        'node_modules/winfsp': { license: 'GPL-3.0' },
      },
    },
  });
  assert.equal(res.status, 0, `expected pass for WinFsp, got stderr=${res.stderr}`);
});

test('rejects BearDrive reference in go.mod', () => {
  const res = runCheck({
    lockfile: { packages: { '': { name: 'onno-web' } } },
    goMod: 'module github.com/onno-drive/onno\n\ngo 1.23\n\nrequire github.com/beardrive/core v1.0.0\n',
  });
  assert.notEqual(res.status, 0, `expected failure for BearDrive, got stdout=${res.stdout}`);
});

test('rejects Go dependency with GPL LICENSE file', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'onno-go-license-test-'));
  try {
    const depDir = path.join(tmpDir, 'baddep');
    fs.mkdirSync(path.join(tmpDir, 'web'), { recursive: true });
    fs.mkdirSync(depDir, { recursive: true });
    fs.writeFileSync(path.join(tmpDir, 'LICENSE'), APACHE_LICENSE, 'utf8');
    fs.writeFileSync(path.join(tmpDir, 'web', 'package-lock.json'), JSON.stringify({ packages: { '': {} } }), 'utf8');
    fs.writeFileSync(path.join(depDir, 'go.mod'), 'module example.com/baddep\n\ngo 1.23\n', 'utf8');
    fs.writeFileSync(path.join(depDir, 'LICENSE'), 'GNU GENERAL PUBLIC LICENSE\nVersion 3, 29 June 2007\n', 'utf8');
    fs.writeFileSync(
      path.join(tmpDir, 'go.mod'),
      'module example.com/root\n\ngo 1.23\n\nrequire example.com/baddep v0.0.0\n\nreplace example.com/baddep => ./baddep\n',
      'utf8',
    );
    const res = spawnSync(process.execPath, [CHECK_SCRIPT], { cwd: tmpDir, encoding: 'utf8' });
    assert.notEqual(res.status, 0, `expected failure for GPL Go dep, got stdout=${res.stdout}`);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});
