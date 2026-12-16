import { test as base, expect } from '@playwright/test';
import { spawn, type ChildProcess } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const REPO_ROOT = path.resolve(__dirname, '..', '..');

export interface IsolatedServer {
  baseURL: string;
  dataDir: string;
  stop: () => Promise<void>;
}

function getFreePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      if (!addr || typeof addr === 'string') {
        srv.close();
        reject(new Error('Failed to allocate free loopback port'));
        return;
      }
      const { port } = addr;
      srv.close(() => resolve(port));
    });
  });
}

function resolveBinaryPath(): string {
  if (process.env.OP_BINARY_PATH && fs.existsSync(process.env.OP_BINARY_PATH)) {
    return process.env.OP_BINARY_PATH;
  }
  const exe = process.platform === 'win32' ? '.exe' : '';
  const candidates = [
    path.join(REPO_ROOT, 'data', `openportfolio-pw${exe}`),
    path.join(REPO_ROOT, 'data', `openportfolio-m4${exe}`),
    path.join(REPO_ROOT, `openportfolio${exe}`),
  ];
  for (const c of candidates) {
    if (fs.existsSync(c)) return c;
  }
  throw new Error(
    `OpenPortfolio test binary not found. Set OP_BINARY_PATH or run "go build -o data/openportfolio-pw${exe} ./cmd/openportfolio" from repo root.`,
  );
}

async function waitForHealth(baseURL: string, child: ChildProcess, stderrChunks: string[]): Promise<void> {
  const deadline = Date.now() + 20_000;
  while (Date.now() < deadline) {
    if (child.exitCode !== null) {
      throw new Error(`OpenPortfolio server exited early (code=${child.exitCode}): ${stderrChunks.join('')}`);
    }
    try {
      const res = await fetch(`${baseURL}/healthz`);
      if (res.ok) return;
    } catch {
      // retry until ready
    }
    await new Promise((r) => setTimeout(r, 75));
  }
  throw new Error(`Timed out waiting for ${baseURL}/healthz: ${stderrChunks.join('')}`);
}

export async function startIsolatedServer(
  label: string,
  extraEnv: Record<string, string> = {},
): Promise<IsolatedServer> {
  const binPath = resolveBinaryPath();
  const port = await getFreePort();
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), `op-pw-${label}-`));
  const baseURL = `http://127.0.0.1:${port}`;
  const stderrChunks: string[] = [];

  const child = spawn(binPath, ['serve'], {
    cwd: REPO_ROOT,
    env: {
      ...process.env,
      OPENPORTFOLIO_ENV: 'development',
      OPENPORTFOLIO_SEED_SYNTHETIC: 'true',
      OPENPORTFOLIO_LISTEN_ADDR: `127.0.0.1:${port}`,
      OPENPORTFOLIO_DATA_DIR: dataDir,
      OPENPORTFOLIO_AUTH_TOKEN: '',
      OPENPORTFOLIO_TIMEZONE: 'Europe/Vienna',
      ...extraEnv,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  child.stderr?.on('data', (chunk) => stderrChunks.push(String(chunk)));

  try {
    await waitForHealth(baseURL, child, stderrChunks);
  } catch (err) {
    child.kill('SIGKILL');
    fs.rmSync(dataDir, { recursive: true, force: true });
    throw err;
  }

  const stop = async () => {
    if (child.exitCode === null) {
      child.kill();
      await new Promise<void>((resolve) => {
        const timer = setTimeout(() => {
          if (child.exitCode === null) child.kill('SIGKILL');
          resolve();
        }, 3000);
        child.once('exit', () => {
          clearTimeout(timer);
          resolve();
        });
      });
    }
    // Brief retry on Windows for SQLite file handle release
    for (let i = 0; i < 5; i++) {
      try {
        fs.rmSync(dataDir, { recursive: true, force: true });
        break;
      } catch {
        await new Promise((r) => setTimeout(r, 100));
      }
    }
  };

  return { baseURL, dataDir, stop };
}

/**
 * K38 / R16: Mutating test fixture.
 * Spawns a dedicated OpenPortfolio process with its own fresh SQLite DB, receipts, and backups
 * for EVERY single test (including retries), guaranteeing zero cross-test state leakage
 * regardless of execution order or parallel worker count.
 */
export const test = base.extend<{ isolatedServer: IsolatedServer }>({
  isolatedServer: async ({}, use) => {
    const srv = await startIsolatedServer('mut');
    try {
      await use(srv);
    } finally {
      await srv.stop();
    }
  },
  baseURL: async ({ isolatedServer }, use) => {
    await use(isolatedServer.baseURL);
  },
});

/**
 * K38 / R16: Read-only viewport/visual test fixture.
 * Spawns one isolated OpenPortfolio process per worker exclusively for strictly read-only tests,
 * never shared with any mutating test and torn down cleanly on worker exit.
 */
export const readOnlyTest = base.extend<{}, { roServer: IsolatedServer }>({
  roServer: [
    async ({}, use) => {
      const srv = await startIsolatedServer('ro');
      try {
        await use(srv);
      } finally {
        await srv.stop();
      }
    },
    { scope: 'worker' },
  ],
  baseURL: async ({ roServer }, use) => {
    await use(roServer.baseURL);
  },
});

export { expect };
