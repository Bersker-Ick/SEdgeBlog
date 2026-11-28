#!/usr/bin/env node
// 查询 CNB 云原生构建（CI）的流水线状态。
//
// 为什么需要这个脚本：CNB 的构建接口只认 Bearer token，而 `~/.cnb/token` 里的
// access_token 只有一天有效期；`cnb` CLI 会在调用前自动用 refresh_token 换新的，
// 手写 curl 不会。直接用 curl 就会「有时能读、有时 401」——差别只在 token 是否过期。
// 本脚本复刻 CLI 的刷新逻辑并写回同一份文件，所以它与 `cnb` 命令始终共享登录态。
//
// 用法：
//   node tools/ci/cnb-status.mjs                # main 上最近一次构建
//   node tools/ci/cnb-status.mjs --sha 3ab7daf  # 指定提交（前缀匹配）
//   node tools/ci/cnb-status.mjs --sn cnb-...   # 指定构建号
//   node tools/ci/cnb-status.mjs --watch        # 轮询到全部结束
//   node tools/ci/cnb-status.mjs --json         # 原始 JSON
//
// 退出码：0 全部成功；1 有失败/取消；2 仍在进行；3 查询本身出错。
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';

const TOKEN_FILE = process.env.CNB_TOKEN_FILE || join(homedir(), '.cnb', 'token');
const PLATFORM = 'https://cnb.cool';
const API = 'https://api.cnb.cool';

const args = process.argv.slice(2);
const flag = (name) => args.includes(name);
const value = (name, fallback = '') => {
  const i = args.indexOf(name);
  return i >= 0 && args[i + 1] ? args[i + 1] : fallback;
};

function fail(message, code = 3) {
  console.error(message);
  process.exit(code);
}

function repoSlug() {
  if (process.env.CNB_REPO) return process.env.CNB_REPO;
  for (const remote of ['cnb', 'origin']) {
    try {
      const url = execFileSync('git', ['remote', 'get-url', remote], {
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'ignore'],
      }).trim();
      const m = url.match(/cnb\.cool[/:]([^/]+\/[^/.]+?)(?:\.git)?$/);
      if (m) return m[1];
    } catch {
      // 没有该远端就换下一个
    }
  }
  fail('无法从 git 远端推断仓库路径，请设置 CNB_REPO=owner/repo');
}

function readAuth() {
  let store;
  try {
    store = JSON.parse(readFileSync(TOKEN_FILE, 'utf8'));
  } catch {
    fail(`读不到 ${TOKEN_FILE}，先执行 cnb login`);
  }
  const auth = store?.auths?.['cnb.cool'] || store?.auths?.[PLATFORM];
  if (!auth?.access_token) fail(`${TOKEN_FILE} 里没有 cnb.cool 的 access_token，先执行 cnb login`);
  return { store, auth };
}

function saveAuth(store, auth) {
  store.auths['cnb.cool'] = auth;
  writeFileSync(TOKEN_FILE, JSON.stringify(store, null, 2), { mode: 0o600 });
}

async function refreshAuth(store, auth) {
  if (!auth.refresh_token) {
    fail('access_token 已过期且没有 refresh_token，执行 cnb login 重新授权');
  }
  const base = (auth.platform_url || PLATFORM).replace(/\/+$/, '');
  const res = await fetch(`${base}/oauth2/token`, {
    method: 'POST',
    headers: { 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({
      grant_type: 'refresh_token',
      refresh_token: auth.refresh_token,
      client_id: auth.client_id || 'cnb_cli',
    }),
  });
  if (!res.ok) {
    fail(`刷新 token 失败（HTTP ${res.status}），执行 cnb login 重新授权`);
  }
  const data = await res.json();
  const next = {
    ...auth,
    access_token: data.access_token,
    expires_at: Math.floor(Date.now() / 1000) + (data.expires_in || 0),
    refresh_token: data.refresh_token || auth.refresh_token,
  };
  saveAuth(store, next);
  return next;
}

async function token(force = false) {
  const { store, auth } = readAuth();
  const now = Math.floor(Date.now() / 1000);
  // 留 60 秒余量，避免请求发到一半过期
  if (!force && auth.expires_at && now < auth.expires_at - 60) return auth.access_token;
  return (await refreshAuth(store, auth)).access_token;
}

// 缓存 token 并在 401 时强制换一次。`--watch` 会跨越 expiry 边界，只在启动时
// 取一次 token 的话，跑到一半就会 401 退出——那是这个工具最初的 bug。
let bearer = null;

async function api(path) {
  if (!bearer) bearer = await token();
  const send = () =>
    fetch(`${API}${path}`, {
      headers: { authorization: `Bearer ${bearer}`, accept: 'application/json' },
    });
  let res = await send();
  if (res.status === 401) {
    bearer = await token(true);
    res = await send();
  }
  if (res.status === 401) fail('token 被拒（401），执行 cnb login 重新授权');
  if (!res.ok) fail(`接口 ${path} 返回 HTTP ${res.status}`);
  return res.json();
}

const pad = (s, n) => {
  const str = String(s ?? '');
  return str + ' '.repeat(Math.max(0, n - [...str].reduce((w, c) => w + (c.charCodeAt(0) > 0x2e80 ? 2 : 1), 0)));
};

const duration = (ms) => {
  if (!ms || ms < 0) return '-';
  const s = Math.round(ms / 1000);
  return s >= 60 ? `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s` : `${s}s`;
};

const STATUS_LABEL = {
  success: '成功',
  error: '失败',
  failure: '失败',
  cancel: '取消',
  cancelled: '取消',
  pending: '等待',
  running: '进行中',
  queued: '排队',
  skipped: '跳过',
  skip: '跳过',
};
// 2026-11-28 起 .cnb.yml 的构建类流水线带 ifModify：只改 Markdown 时不跑，
// 平台的终态可能是 skipped。把它算作「已结束」而不是「还在跑」，否则
// --watch 会一直转；它也不算失败。
const SKIPPED = ['skipped', 'skip', 'ignored'];
const isSkipped = (s) => SKIPPED.includes(s);
const isDone = (s) =>
  ['success', 'error', 'failure', 'cancel', 'cancelled'].includes(s) || isSkipped(s);
const isBad = (s) => ['error', 'failure', 'cancel', 'cancelled'].includes(s);
const colour = (s) =>
  !process.stdout.isTTY ? String(s) : isBad(s) ? `\x1b[31m${s}\x1b[0m` : s === 'success' ? `\x1b[32m${s}\x1b[0m` : `\x1b[33m${s}\x1b[0m`;

async function latestBuild(slug) {
  const wantSn = value('--sn');
  const wantSha = value('--sha');
  const query = new URLSearchParams({ targetRef: 'main', page_size: '50' });
  const list = await api(`/${slug}/-/build/logs?${query}`);
  const rows = list?.data || [];
  // sha 在接口侧要求完整 40 位，这里按前缀在本地匹配，短 SHA 也能用
  const row = rows.find(
    (r) => (!wantSn || r.sn === wantSn) && (!wantSha || (r.sha || '').startsWith(wantSha)),
  );
  if (!row) {
    if (wantSn) return { sn: wantSn };
    fail(`最近 50 次构建里没有匹配项（sha=${wantSha || '任意'}）`);
  }
  return {
    sn: row.sn,
    sha: row.sha,
    status: row.status,
    title: row.title || row.commitTitle,
    branch: row.targetRef,
    event: row.event,
    createTime: row.createTime,
    duration: row.duration,
  };
}

// 构建级状态字段来自列表接口，聚合结果会比流水线级晚一拍：
// 11 条流水线全绿后它仍可能停在 pending。显示时以流水线统计为准，
// 否则一次全绿会被读成「还在等」。--json 仍输出原始字段。
function deriveStatus(build, pipelines) {
  if (!pipelines.length) return build.status;
  if (pipelines.some((p) => isBad(p.status))) {
    return build.status === 'cancelled' ? build.status : 'failed';
  }
  if (pipelines.every((p) => p.status === 'success' || isSkipped(p.status)))
    return 'success';
  return build.status === 'pending' ? 'running' : build.status;
}

async function report(build, slug) {
  const detail = await api(`/${slug}/-/build/status/${build.sn}`);
  const pipelines = Object.values(detail?.pipelinesStatus || {});
  if (flag('--json')) {
    console.log(JSON.stringify({ build, detail }, null, 2));
    return pipelines;
  }

  const head = [
    `${build.sha ? build.sha.slice(0, 8) : '?'}`,
    build.branch || '',
    build.event || '',
    `${STATUS_LABEL[deriveStatus(build, pipelines)] || build.status}`,
    duration(build.duration),
    (build.title || '').split('\n')[0].slice(0, 60),
  ].join('  ');
  console.log(`\n构建 ${build.sn}  ${head}`);
  console.log('');
  console.log(`${pad('流水线', 26)}${pad('状态', 10)}${pad('耗时', 10)}失败阶段`);
  for (const p of pipelines) {
    const failed = (p.stages || []).filter((s) => isBad(s.status));
    console.log(
      `${pad(p.name, 26)}${pad(colour(STATUS_LABEL[p.status] || p.status), 10)}${pad(duration(p.duration), 10)}${
        failed.length ? failed.map((s) => s.name).join(', ') : ''
      }`,
    );
  }
  const total = pipelines.length;
  const ok = pipelines.filter((p) => p.status === 'success').length;
  const bad = pipelines.filter((p) => isBad(p.status)).length;
  const skipped = pipelines.filter((p) => isSkipped(p.status)).length;
  const running = total - ok - bad - skipped;
  console.log('');
  console.log(
    `共 ${total} 条流水线：${ok} 成功、${bad} 失败/取消、${skipped} 跳过、${running} 未结束`,
  );
  return pipelines;
}

async function main() {
  const slug = repoSlug();
  const build = await latestBuild(slug);

  let pipelines = await report(build, slug);
  const allDone = () => pipelines.length > 0 && pipelines.every((p) => isDone(p.status));

  if (flag('--watch')) {
    const interval = Number(value('--interval', '30')) * 1000;
    while (!allDone()) {
      await new Promise((r) => setTimeout(r, interval));
      const build2 = await latestBuild(slug);
      pipelines = await report({ ...build, ...build2 }, slug);
    }
  }

  if (pipelines.some((p) => isBad(p.status))) process.exit(1);
  if (!allDone()) process.exit(2);
  process.exit(0);
}

main().catch((error) => fail(`查询失败：${error.message}`));
