import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
const image = process.env.SEDGE_DOCKER_IMAGE || 'sedgeblog:local';
const identity = `sedgeblog-smoke-${randomUUID().slice(0, 8)}`;
const volume = `${identity}-data`;
function docker(args, input) {
  return new Promise((accept, reject) => {
    const child = spawn('docker', args, {
      shell: false,
      stdio: ['pipe', 'pipe', 'pipe'],
    });
    let stdout = '',
      stderr = '';
    const timer = setTimeout(() => child.kill('SIGKILL'), 360_000);
    child.stdout.on('data', (b) => (stdout += b));
    child.stderr.on('data', (b) => (stderr += b));
    child.on('error', reject);
    child.on('close', (code) => {
      clearTimeout(timer);
      code === 0
        ? accept(stdout.trim())
        : reject(new Error(`Docker ${args[0]} failed: ${stderr.slice(-3000)}`));
    });
    child.stdin.end(input);
  });
}
let created = false,
  volumeCreated = false;
try {
  await docker(['info', '--format', '{{.ServerVersion}}']);
  await docker([
    'volume',
    'create',
    '--label',
    `sedgeblog.smoke=${identity}`,
    volume,
  ]);
  volumeCreated = true;
  await docker([
    'run',
    '-d',
    '--name',
    identity,
    '--label',
    `sedgeblog.smoke=${identity}`,
    '--init',
    '--read-only',
    '--cap-drop',
    'ALL',
    '--security-opt',
    'no-new-privileges:true',
    '--pids-limit',
    '256',
    '--memory',
    '3g',
    '--cpus',
    '2',
    '--tmpfs',
    '/tmp:rw,nosuid,size=512m,mode=1777',
    '--mount',
    `type=volume,source=${volume},target=/data`,
    '-p',
    '127.0.0.1::3000',
    image,
  ]);
  created = true;
  const port = (await docker(['port', identity, '3000/tcp'])).trim();
  const origin = `http://${port}`;
  let ready = false;
  for (let i = 0; i < 40; i++) {
    try {
      const r = await fetch(origin + '/health', {
        signal: AbortSignal.timeout(1000),
      });
      if (r.ok) {
        ready = true;
        break;
      }
    } catch {}
    await new Promise((r) => setTimeout(r, 500));
  }
  assert.ok(ready, '容器未进入可用状态');
  assert.equal((await fetch(origin + '/admin/')).status, 200);
  assert.equal((await fetch(origin + '/api/admin/contents')).status, 401);
  const checks = JSON.parse(
    await docker(
      [
        'exec',
        '-i',
        identity,
        'node',
        '--import',
        'tsx',
        '--input-type=module',
        '-',
      ],
      `
 import {openDb} from './apps/server/src/db.ts';
 import {buildRelease} from './packages/publisher/src/index.ts';
 import {SiteSettingsSchema} from './packages/contracts/src/index.ts';
 import {publishingTheme} from './apps/server/src/themes.ts';
 import {randomUUID} from 'node:crypto';
 import {access} from 'node:fs/promises';
 const password=randomUUID()+randomUUID();process.env.SEDGE_ADMIN_PASSWORD=password;process.argv=[process.execPath,'tools/manage.ts','setup','--username','smoke'];const print=console.log;console.log=()=>{};try{await import('./tools/manage.ts');}finally{console.log=print;delete process.env.SEDGE_ADMIN_PASSWORD;}
 const origin='http://127.0.0.1:3000';const login=await fetch(origin+'/api/auth/login',{method:'POST',headers:{'Content-Type':'application/json',Origin:origin},body:JSON.stringify({username:'smoke',password})});if(!login.ok)throw new Error('login_failed');const csrf=(await login.json()).data.csrfToken;const cookie=login.headers.getSetCookie().map(x=>x.split(';')[0]).join('; ');
 const saved=await fetch(origin+'/api/admin/contents',{method:'POST',headers:{'Content-Type':'application/json',Origin:origin,Cookie:cookie,'x-csrf-token':csrf},body:JSON.stringify({title:'Docker 发布验证',path:'/docker-smoke',body:'容器内静态正文与公式：$a^2+b^2=c^2$',publishedAt:'2026-09-05T00:00:00.000Z'})});if(saved.status!==201)throw new Error('save_failed');
 // This smoke verifies core image packaging with explicit trusted local rendering; isolated runner is verified separately.
 process.env.SEDGE_THEME_BUILD_MODE='trusted-local';const themeDb=openDb();const theme=publishingTheme(themeDb);themeDb.close();
 const item=(await saved.json()).data;const stamp='2026-09-05T00:00:00.000Z';const bundle={schemaVersion:2,theme,releaseId:'docker-smoke',generation:1,generatedAt:stamp,settings:SiteSettingsSchema.parse({apiUrl:''}),contents:[{...item.content,id:item.id,revision:item.revision,publishedAt:stamp,updatedAt:stamp,snapshot:{comments:[],likes:0,views:0,generatedAt:stamp}}],redirects:[]};const built=await buildRelease(bundle,'/data/releases/docker-smoke');
 let privateInputPresent=false;for(const path of ['/app/.local','/app/资料','/app/.git'])try{await access(path);privateInputPresent=true;}catch{}
 const db2=openDb();const sqlite=db2.prepare('select sqlite_version() version').get().version;db2.close();console.log(JSON.stringify({uid:process.getuid(),node:process.version,sqlite,files:built.manifest.files.length,privateInputPresent}));
 `,
    ),
  );
  let healthy = false;
  for (let i = 0; i < 80; i++) {
    if (
      (await docker([
        'inspect',
        '--format',
        '{{.State.Health.Status}}',
        identity,
      ])) === 'healthy'
    ) {
      healthy = true;
      break;
    }
    await new Promise((r) => setTimeout(r, 500));
  }
  assert.ok(healthy, 'Docker健康检查未通过');
  assert.equal(checks.uid, 1000);
  assert.equal(checks.privateInputPresent, false);
  assert.ok(checks.files > 10);
  const full = JSON.parse(
    await docker([
      'exec',
      identity,
      'node',
      '--import',
      'tsx',
      'tools/manage.ts',
      'backup',
      '--full',
    ]),
  );
  const restored = JSON.parse(
    await docker([
      'exec',
      identity,
      'node',
      '--import',
      'tsx',
      'tools/manage.ts',
      'restore',
      '--source',
      `/data/backups/${full.id}.tar.gz`,
      '--destination',
      '/data/restore-smoke',
    ]),
  );
  assert.equal(restored.restored, true);
  await docker(['restart', '--time', '30', identity]);
  const persisted = JSON.parse(
    await docker([
      'exec',
      identity,
      'node',
      '--import',
      'tsx',
      '--input-type=module',
      '-e',
      "import{openDb}from'./apps/server/src/db.ts';const db=openDb();console.log(JSON.stringify({count:db.prepare('SELECT count(*) n FROM contents').get().n,integrity:db.pragma('integrity_check')[0].integrity_check}));db.close();",
    ]),
  );
  assert.equal(persisted.count, 1);
  assert.equal(persisted.integrity, 'ok');
  console.log(
    JSON.stringify({
      image,
      health: true,
      admin: true,
      authentication: true,
      ...checks,
      restartPersistence: true,
      fullBackupRestore: true,
      themeBuildMode: 'trusted-local',
    }),
  );
} catch (error) {
  if (created) {
    const directory = '.local/docker-smoke';
    await mkdir(directory, { recursive: true });
    let diagnostic = '';
    try {
      diagnostic = await docker([
        'exec',
        identity,
        'cat',
        '/data/releases/docker-smoke.build.log',
      ]);
    } catch {}
    await writeFile(
      `${directory}/${identity}.log`,
      `${String(error)}\n${diagnostic}`,
      { mode: 0o600 },
    );
    console.error(`容器检查诊断：${directory}/${identity}.log`);
  }
  throw error;
} finally {
  if (created) {
    const label = await docker([
      'inspect',
      '--format',
      '{{ index .Config.Labels "sedgeblog.smoke" }}',
      identity,
    ]);
    if (label === identity) await docker(['rm', '-f', identity]);
  }
  if (volumeCreated) {
    const label = await docker([
      'volume',
      'inspect',
      '--format',
      '{{ index .Labels "sedgeblog.smoke" }}',
      volume,
    ]);
    if (label === identity) await docker(['volume', 'rm', volume]);
  }
}
