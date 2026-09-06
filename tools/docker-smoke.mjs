import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
const image = process.env.SEDGE_DOCKER_IMAGE || 'sedgeblog:local';
const identity = `sedgeblog-smoke-${randomUUID().slice(0, 8)}`;
const volume = `${identity}-data`,
  secretVolume = `${identity}-secrets`;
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
const execModule = (code) =>
  docker(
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
    code,
  );
async function waitReady(origin) {
  for (let i = 0; i < 60; i++) {
    try {
      if (
        (await fetch(origin + '/health', { signal: AbortSignal.timeout(1000) }))
          .ok
      )
        return;
    } catch {}
    await new Promise((r) => setTimeout(r, 500));
  }
  throw Error('容器未进入可用状态');
}
let created = false,
  volumeCreated = false,
  secretVolumeCreated = false;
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
    'volume',
    'create',
    '--label',
    `sedgeblog.smoke=${identity}`,
    secretVolume,
  ]);
  secretVolumeCreated = true;
  // A separate, read-only secret mount survives restart and is excluded from data backups.
  // The generated key never leaves this container-side script or appears in process arguments/output.
  await docker(
    [
      'run',
      '--rm',
      '-i',
      '--network',
      'none',
      '--read-only',
      '--user',
      '0',
      '--cap-drop',
      'ALL',
      '--cap-add',
      'CHOWN',
      '--mount',
      `type=volume,source=${secretVolume},target=/run/secrets`,
      image,
      'node',
      '--input-type=module',
      '-',
    ],
    `
    import {randomBytes} from 'node:crypto';import {writeFile,chown} from 'node:fs/promises';
    const path='/run/secrets/security-keyring.json';await writeFile(path,JSON.stringify({active:'smoke-key',keys:{'smoke-key':randomBytes(32).toString('base64')}}),{mode:0o600});await chown(path,1000,1000);
  `,
  );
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
    '--memory-swap',
    '3g',
    '--cpus',
    '2',
    '--tmpfs',
    '/tmp:rw,nosuid,size=512m,mode=1777',
    '--mount',
    `type=volume,source=${volume},target=/data`,
    '--mount',
    `type=volume,source=${secretVolume},target=/run/secrets,readonly`,
    '-e',
    'ALLOWED_ORIGINS=http://127.0.0.1:3000',
    '-e',
    'SEDGE_AUTH_ORIGINS=http://127.0.0.1:3000',
    '-e',
    'SEDGE_AUTH_RP_ID=127.0.0.1',
    '-e',
    'SEDGE_SECURITY_KEYRING_FILE=/run/secrets/security-keyring.json',
    '-p',
    '127.0.0.1::3000',
    image,
  ]);
  created = true;
  let origin = `http://${await docker(['port', identity, '3000/tcp'])}`;
  await waitReady(origin);
  const adminResponse = await fetch(origin + '/admin/');
  assert.equal(adminResponse.status, 200);
  assert.equal(adminResponse.headers.get('referrer-policy'), 'no-referrer');
  assert.ok(
    adminResponse.headers
      .get('content-security-policy')
      ?.includes("'wasm-unsafe-eval'"),
  );
  assert.ok(
    adminResponse.headers.get('content-security-policy')?.includes('media-src'),
  );
  assert.equal((await fetch(origin + '/api/admin/contents')).status, 401);
  const runtime = JSON.parse(
    await docker(['inspect', '--format', '{{json .HostConfig}}', identity]),
  );
  assert.equal(runtime.ReadonlyRootfs, true);
  const checks = JSON.parse(
    await execModule(`
    import assert from 'node:assert/strict';import {openDb} from './apps/server/src/db.ts';
    import {buildRelease} from './packages/publisher/src/index.ts';import {SiteSettingsSchema,ImageRecipeSchema} from './packages/contracts/src/index.ts';
    import {publishingTheme} from './apps/server/src/themes.ts';import {randomUUID} from 'node:crypto';import {access,writeFile} from 'node:fs/promises';import {generateSync} from 'otplib';
    import {assetCapabilities,scanAsset,processAssetImage} from './apps/server/src/asset-process.ts';import sharp from 'sharp';
    const password=randomUUID()+randomUUID();process.env.SEDGE_ADMIN_PASSWORD=password;process.argv=[process.execPath,'tools/manage.ts','setup','--username','smoke'];const print=console.log;console.log=()=>{};try{await import('./tools/manage.ts');}finally{console.log=print;delete process.env.SEDGE_ADMIN_PASSWORD;}
    const origin='http://127.0.0.1:3000',jar=new Map();let csrf='';
    async function request(path,method='GET',body,requestOrigin=origin){const headers={'Content-Type':'application/json',Origin:requestOrigin,Cookie:[...jar].map(([k,v])=>k+'='+v).join('; ')};if(csrf)headers['x-csrf-token']=csrf;const r=await fetch(origin+path,{method,headers,...(body===undefined?{}:{body:JSON.stringify(body)})});for(const raw of r.headers.getSetCookie()){const cookie=raw.split(';')[0],split=cookie.indexOf('=');jar.set(cookie.slice(0,split),cookie.slice(split+1));}const data=await r.json();return {status:r.status,data:data.data,code:data.error?.code};}
    assert.equal((await request('/api/auth/login','POST',{username:'smoke',password},'https://untrusted.invalid')).status,403);
    const login=await request('/api/auth/login','POST',{username:'smoke',password});assert.equal(login.status,200,login.code);assert.equal(login.data.role,'owner');csrf=login.data.csrfToken;
    const initialCookie=[...jar].map(([k,v])=>k+'='+v).join('; ');
    const saved=await request('/api/admin/contents','POST',{title:'Docker 发布验证',path:'/docker-smoke',body:'容器内静态正文与公式：$a^2+b^2=c^2$',publishedAt:'2026-09-05T00:00:00.000Z'});assert.equal(saved.status,201,saved.code);
    const setup=await request('/api/admin/security/totp/setup','POST',{});assert.equal(setup.status,200,setup.code);
    const confirmed=await request('/api/admin/security/totp/confirm','POST',{challengeId:setup.data.challengeId,code:generateSync({secret:setup.data.secret})});assert.equal(confirmed.status,200,confirmed.code);assert.equal(confirmed.data.recoveryCodes.length,10);csrf=confirmed.data.session.csrfToken;
    assert.equal((await fetch(origin+'/api/admin/contents',{headers:{Cookie:initialCookie}})).status,401);
    const challenge=await request('/api/auth/login','POST',{username:'smoke',password});assert.equal(challenge.status,200,challenge.code);assert.equal(challenge.data.next,'totp');
    await new Promise(r=>setTimeout(r,(Math.floor(Date.now()/30000)+1)*30000-Date.now()+40));
    const verified=await request('/api/auth/mfa/verify','POST',{challengeId:challenge.data.challengeId,code:generateSync({secret:setup.data.secret})});assert.equal(verified.status,200,verified.code);csrf=verified.data.csrfToken;
    assert.equal((await request('/api/admin/contents')).status,200);
    assert.equal((await request('/api/auth/mfa/verify','POST',{challengeId:challenge.data.challengeId,code:generateSync({secret:setup.data.secret})})).status,400);
    // Core packaging uses explicit trusted local rendering. Root verifies the isolated theme runner separately.
    process.env.SEDGE_THEME_BUILD_MODE='trusted-local';const themeDb=openDb();const theme=publishingTheme(themeDb);themeDb.close();
    const item=saved.data,stamp='2026-09-05T00:00:00.000Z';const bundle={schemaVersion:2,theme,releaseId:'docker-smoke',generation:1,generatedAt:stamp,settings:SiteSettingsSchema.parse({apiUrl:''}),contents:[{...item.content,id:item.id,revision:item.revision,publishedAt:stamp,updatedAt:stamp,snapshot:{comments:[],likes:0,views:0,generatedAt:stamp}}],redirects:[]};const built=await buildRelease(bundle,'/data/releases/docker-smoke');
    await sharp({create:{width:1600,height:1000,channels:3,background:'blue'}}).png().toFile('/tmp/source.png');const image=await processAssetImage('/tmp/source.png','/tmp/variants',ImageRecipeSchema.parse({}));assert.equal(image.files.length,4);assert.ok(image.peakRssKiB<512*1024);
    const capabilities=await assetCapabilities();await writeFile('/tmp/clean.pdf','%PDF-1.7\\n1 0 obj\\n<< /Type /Catalog >>\\nendobj\\n%%EOF\\n');const scan=await scanAsset('/tmp/clean.pdf');assert.equal(capabilities.attachments,false);assert.equal(scan.state,'unavailable');assert.equal(capabilities.probeConfigured,true);
    let privateInputPresent=false;for(const path of ['/app/.local','/app/资料','/app/.git'])try{await access(path);privateInputPresent=true;}catch{}
    const db2=openDb(),sqlite=db2.prepare('select sqlite_version() version').get().version;db2.close();
    console.log(JSON.stringify({uid:process.getuid(),node:process.version,sqlite,files:built.manifest.files.length,privateInputPresent,mfaEnrollment:true,mfaLogin:true,mfaReplayRejected:true,priorSessionRevoked:true,untrustedOriginRejected:true,imageProcessing:{files:image.files.length,peakRssKiB:image.peakRssKiB},attachmentsEnabled:capabilities.attachments,scannerState:scan.state,ffprobeConfigured:capabilities.probeConfigured}));
  `),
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
  const restoreChecks = JSON.parse(
    await execModule(`
    import {openDb} from './apps/server/src/db.ts';import {readFile} from 'node:fs/promises';const db=openDb('/data/restore-smoke/blog.sqlite');const manifest=JSON.parse(await readFile('/data/restore-smoke/manifest.json','utf8'));console.log(JSON.stringify({restoreLocked:db.prepare('SELECT restore_locked FROM security_state WHERE id=1').get().restore_locked,totp:db.prepare('SELECT count(*) n FROM account_totp').get().n,sessions:db.prepare('SELECT count(*) n FROM sessions').get().n,keyringIncluded:manifest.files.some(f=>f.path.includes('keyring'))}));db.close();
  `),
  );
  assert.equal(restoreChecks.restoreLocked, 1);
  assert.equal(restoreChecks.totp, 1);
  assert.equal(restoreChecks.sessions, 0);
  assert.equal(restoreChecks.keyringIncluded, false);
  await docker(['restart', '--time', '30', identity]);
  origin = `http://${await docker(['port', identity, '3000/tcp'])}`;
  await waitReady(origin);
  const persisted = JSON.parse(
    await execModule(`
    import {openDb} from './apps/server/src/db.ts';import {openSecret} from './apps/server/src/security.ts';const db=openDb(),totp=db.prepare('SELECT * FROM account_totp').get();console.log(JSON.stringify({count:db.prepare('SELECT count(*) n FROM contents').get().n,integrity:db.pragma('integrity_check')[0].integrity_check,mfaSecretReadable:!!openSecret(totp.account_id,'totp',totp.encrypted_secret,totp.key_id)}));db.close();
  `),
  );
  assert.equal(persisted.count, 1);
  assert.equal(persisted.integrity, 'ok');
  assert.equal(persisted.mfaSecretReadable, true);
  const result = {
    image,
    health: true,
    admin: true,
    authentication: true,
    readOnlyRoot: true,
    ...checks,
    restartPersistence: true,
    fullBackupRestore: true,
    restoreChecks,
    mfaSecretAfterRestart: true,
    themeBuildMode: 'trusted-local',
  };
  await mkdir('.local/docker-smoke', { recursive: true });
  await writeFile(
    `.local/docker-smoke/${identity}.json`,
    JSON.stringify(result, null, 2) + '\n',
    { mode: 0o600 },
  );
  console.log(
    JSON.stringify({
      ...result,
      evidence: `.local/docker-smoke/${identity}.json`,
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
    try {
      diagnostic +=
        '\nCONTAINER STATE\n' +
        (await docker(['inspect', '--format', '{{json .State}}', identity]));
      diagnostic +=
        '\nCONTAINER LOGS\n' +
        (await docker(['logs', '--tail', '80', identity]));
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
  for (const [name, exists] of [
    [volume, volumeCreated],
    [secretVolume, secretVolumeCreated],
  ])
    if (exists) {
      const label = await docker([
        'volume',
        'inspect',
        '--format',
        '{{ index .Labels "sedgeblog.smoke" }}',
        name,
      ]);
      if (label === identity) await docker(['volume', 'rm', name]);
    }
}
