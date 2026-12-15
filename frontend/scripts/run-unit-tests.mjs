import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import * as esbuild from 'esbuild';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const frontendRoot = path.resolve(__dirname, '..');
const entry = path.join(frontendRoot, 'src', '__tests__', 'ui-states.test.tsx');
const tmpDir = fs.mkdtempSync(path.join(frontendRoot, 'node_modules', '.op-unit-'));
const outfile = path.join(tmpDir, 'ui-states.test.cjs');

try {
  await esbuild.build({
    entryPoints: [entry],
    bundle: true,
    platform: 'node',
    format: 'cjs',
    jsx: 'automatic',
    outfile,
    alias: {
      '@': path.join(frontendRoot, 'src'),
    },
    external: ['node:*'],
    loader: { '.ts': 'ts', '.tsx': 'tsx' },
  });

  const res = spawnSync(process.execPath, ['--test', outfile], {
    stdio: 'inherit',
    cwd: frontendRoot,
  });
  process.exitCode = res.status ?? 1;
} finally {
  fs.rmSync(tmpDir, { recursive: true, force: true });
}
