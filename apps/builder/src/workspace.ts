import { mkdirSync, readFileSync, writeFileSync, existsSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';

export interface DeviceState {
  server: string;
  deviceId: string;
  token: string;
  name: string;
}

/** Everything lives outside the repository: `%LOCALAPPDATA%\sedge-builder`. */
export function baseDir(env: NodeJS.ProcessEnv = process.env): string {
  const root = env.LOCALAPPDATA ?? env.APPDATA ?? homedir();
  return join(root, 'sedge-builder');
}

export function statePath(dir = baseDir()): string {
  return join(dir, 'state.json');
}

export function readState(dir = baseDir()): DeviceState | null {
  const path = statePath(dir);
  if (!existsSync(path)) return null;
  try {
    const value = JSON.parse(readFileSync(path, 'utf8')) as DeviceState;
    if (!value || typeof value.token !== 'string' || !value.token) return null;
    return value;
  } catch {
    return null;
  }
}

export function writeState(state: DeviceState, dir = baseDir()): void {
  mkdirSync(dir, { recursive: true, mode: 0o700 });
  writeFileSync(statePath(dir), `${JSON.stringify(state, null, 2)}\n`, {
    mode: 0o600,
  });
}

export function taskDirectory(taskId: string, dir = baseDir()): string {
  return join(dir, 'work', taskId.replace(/[^A-Za-z0-9_-]/g, ''));
}

export function logDirectory(dir = baseDir()): string {
  return join(dir, 'logs');
}

/** Keeps the newest log only; the repository never sees these files. */
export function writeLog(name: string, body: string, dir = baseDir()): string {
  mkdirSync(logDirectory(dir), { recursive: true, mode: 0o700 });
  const target = join(logDirectory(dir), `${name.replace(/[^A-Za-z0-9_-]/g, '')}.log`);
  writeFileSync(target, body.slice(0, 1_000_000), { mode: 0o600 });
  return target;
}
