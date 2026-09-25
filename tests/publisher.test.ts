import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, writeFile, rm, symlink } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import {
  inventory,
  sha256,
  verifyArtifact,
  reconcileDeployment,
  removeDeployment,
  safeEnvironment,
  DeploymentError,
} from '../packages/publisher/src/index.ts';
test('冻结产物全量摘要能发现新增和篡改文件', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-manifest-'));
  try {
    await writeFile(join(dir, 'index.html'), '正文');
    const files = await inventory(dir);
    await writeFile(
      `${dir}.manifest.json`,
      JSON.stringify({
        releaseId: 'release-a',
        files,
        sha256: sha256(JSON.stringify(files)),
      }),
    );
    await verifyArtifact(dir, 'release-a');
    await writeFile(join(dir, 'new.html'), '新内容');
    await assert.rejects(() => verifyArtifact(dir, 'release-a'), /摘要/);
  } finally {
    await rm(dir, { recursive: true, force: true });
    await rm(`${dir}.manifest.json`, { force: true });
  }
});
test('拒绝公开产物内私密文件和符号链接', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-private-'));
  const linkedRoot = `${dir}-root`;
  try {
    await writeFile(join(dir, '.env'), 'test');
    await assert.rejects(() => inventory(dir), DeploymentError);
    await rm(join(dir, '.env'));
    await symlink('/etc/hosts', join(dir, 'leak'));
    await assert.rejects(() => inventory(dir), /符号链接/);
    await symlink(dir, linkedRoot);
    await assert.rejects(() => inventory(linkedRoot), /无效|符号链接/);
  } finally {
    await rm(dir, { recursive: true, force: true });
    await rm(linkedRoot, { force: true });
  }
});
test('manifest、provider响应和部署资源读取均有硬上限', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'sedge-limits-'));
  const original = globalThis.fetch;
  process.env.CF_TEST_TOKEN = 'test-only';
  try {
    await writeFile(
      `${dir}.manifest.json`,
      Buffer.alloc(8 * 1024 * 1024 + 1),
    );
    await assert.rejects(
      () => verifyArtifact(dir, 'release-a'),
      (error: unknown) =>
        error instanceof DeploymentError && error.code === 'ARTIFACT_LIMIT',
    );
    globalThis.fetch = async () =>
      new Response(Buffer.alloc(16 * 1024 * 1024 + 1));
    const target = {
      id: 'cf-limits',
      provider: 'cloudflare-pages' as const,
      projectName: 'sedge-test',
      environment: 'production' as const,
      branch: 'main',
      accountId: '0'.repeat(32),
      tokenEnv: 'CF_TEST_TOKEN',
    };
    assert.equal(
      (await reconcileDeployment(target, null, 'release-a')).state,
      'unknown',
    );
    globalThis.fetch = async (input) => {
      const url = new URL(String(input));
      if (url.hostname === 'api.cloudflare.com')
        return Response.json({
          success: true,
          result: {
            name: 'sedge-test',
            id: 'project-a',
            subdomain: 'sedge-test.pages.dev',
            source: null,
            production_branch: 'main',
          },
        });
      return new Response('12345');
    };
    const { readDeploymentResource } =
      await import('../packages/publisher/src/index.ts');
    await assert.rejects(
      () =>
        readDeploymentResource(target, '/release.json', undefined, {
          maxBytes: 4,
        }),
      (error: unknown) =>
        error instanceof DeploymentError && error.code === 'RESOURCE_LIMIT',
    );
  } finally {
    globalThis.fetch = original;
    delete process.env.CF_TEST_TOKEN;
    await rm(dir, { recursive: true, force: true });
    await rm(`${dir}.manifest.json`, { force: true });
  }
});

test('Cloudflare核对跨页寻找目标且只读取有界页数', async () => {
  const original = globalThis.fetch;
  process.env.CF_TEST_TOKEN = 'test-only';
  const pages: string[] = [];
  globalThis.fetch = async (input) => {
    const url = new URL(String(input));
    if (url.hostname === 'api.cloudflare.com') {
      if (url.pathname.endsWith('/deployments')) {
        pages.push(url.searchParams.get('page') || '');
        if (url.searchParams.get('page') === '1')
          return Response.json({
            success: true,
            result: Array.from({ length: 100 }, (_, index) => ({
              id: `old-${index}`,
              environment: 'preview',
            })),
          });
        return Response.json({
          success: true,
          result: [
            {
              id: 'deployment-a',
              environment: 'production',
              url: 'https://old.sedge-test.pages.dev',
              latest_stage: { status: 'success' },
              deployment_trigger: {
                metadata: {
                  commit_message: 'sedge:release-a',
                  branch: 'main',
                },
              },
            },
          ],
        });
      }
      return Response.json({
        success: true,
        result: { canonical_deployment: { id: 'deployment-a' } },
      });
    }
    return Response.json({ releaseId: 'release-a' });
  };
  try {
    const result = await reconcileDeployment(
      {
        id: 'cf-pages',
        provider: 'cloudflare-pages',
        projectName: 'sedge-test',
        environment: 'production',
        branch: 'main',
        accountId: '0'.repeat(32),
        tokenEnv: 'CF_TEST_TOKEN',
      },
      null,
      'release-a',
    );
    assert.equal(result.state, 'succeeded', result.error || '');
    assert.deepEqual(pages, ['1', '2']);
  } finally {
    globalThis.fetch = original;
    delete process.env.CF_TEST_TOKEN;
  }
});

test('EdgeOne核对跨页寻找目标并校验环境', async () => {
  const original = globalThis.fetch;
  process.env.EO_TEST_TOKEN = 'test-only';
  const offsets: number[] = [];
  globalThis.fetch = async (input, init) => {
    const url = new URL(String(input));
    if (url.hostname === 'pages-api.cloud.tencent.com') {
      const action = JSON.parse(String(init?.body)).Action;
      if (action === 'DescribePagesProjects')
        return Response.json({
          Code: 0,
          Data: {
            Response: {
              Projects: [
                {
                  Name: 'sedge-test',
                  Provider: 'Upload',
                  ProjectId: 'project-a',
                  PresetDomain: 'preview.edgeone.cool',
                  IsTld: 1,
                },
              ],
            },
          },
        });
      const body = JSON.parse(String(init?.body));
      offsets.push(Number(body.Offset));
      return Response.json({
        Code: 0,
        Data: {
          Response: {
            Deployments:
              body.Offset === 0
                ? Array.from({ length: 50 }, (_, index) => ({
                    DeploymentId: `old-${index}`,
                    Status: 'Success',
                  }))
                : [
                    {
                      DeploymentId: 'deployment-a',
                      Status: 'Success',
                      Env: 'Preview',
                      UsedInProd: false,
                      PreviewUrl: 'https://preview.edgeone.cool',
                    },
                  ],
          },
        },
      });
    }
    return Response.json({ releaseId: 'release-a' });
  };
  try {
    const result = await reconcileDeployment(
      {
        id: 'eo-pages',
        provider: 'edgeone',
        projectName: 'sedge-test',
        projectId: 'project-a',
        environment: 'preview',
        tokenEnv: 'EO_TEST_TOKEN',
      },
      null,
      'release-a',
    );
    assert.equal(result.state, 'succeeded');
    assert.deepEqual(offsets, [0, 50]);
  } finally {
    globalThis.fetch = original;
    delete process.env.EO_TEST_TOKEN;
  }
});

test('构建子进程不继承应用云密钥', () => {
  process.env.SEDGE_TEST_SECRET = 'private';
  assert.equal(safeEnvironment().SEDGE_TEST_SECRET, undefined);
  delete process.env.SEDGE_TEST_SECRET;
});
test('无凭据的结果核对保持unknown，EdgeOne清理能力缺失返回blocked', async () => {
  const target = {
    id: 'eo',
    provider: 'edgeone' as const,
    projectName: 'sedge-test',
    projectId: 'project-a',
    environment: 'production' as const,
    tokenEnv: 'MISSING_TEST_TOKEN',
  };
  assert.equal(
    (await reconcileDeployment(target, null, 'release-a')).state,
    'unknown',
  );
  assert.equal(
    (await removeDeployment(target, 'deployment-a', 'release-a')).state,
    'blocked',
  );
});
test('Cloudflare未找到已发送发布不得标为失败或允许重试', async () => {
  const original = globalThis.fetch;
  process.env.CF_TEST_TOKEN = 'test-only';
  globalThis.fetch = async () =>
    new Response(JSON.stringify({ success: true, result: [] }), {
      headers: { 'Content-Type': 'application/json' },
    });
  try {
    const result = await reconcileDeployment(
      {
        id: 'cf',
        provider: 'cloudflare-pages',
        projectName: 'sedge-test',
        environment: 'production',
        branch: 'main',
        accountId: '0'.repeat(32),
        tokenEnv: 'CF_TEST_TOKEN',
      },
      null,
      'release-a',
    );
    assert.equal(result.state, 'unknown');
  } finally {
    globalThis.fetch = original;
    delete process.env.CF_TEST_TOKEN;
  }
});
test('Cloudflare目标必须显式绑定分支且核对响应身份', async () => {
  const original = globalThis.fetch;
  process.env.CF_TEST_TOKEN = 'test-only';
  let calls = 0;
  globalThis.fetch = async () => {
    calls++;
    return Response.json({
      success: true,
      result: [
        {
          id: 'deployment-a',
          environment: 'preview',
          url: 'https://old.sedge-test.pages.dev',
          latest_stage: { status: 'success' },
          deployment_trigger: {
            metadata: {
              commit_message: 'sedge:release-a',
              branch: 'main',
            },
          },
        },
      ],
    });
  };
  try {
    const base = {
      id: 'cf',
      provider: 'cloudflare-pages' as const,
      projectName: 'sedge-test',
      environment: 'production' as const,
      accountId: '0'.repeat(32),
      tokenEnv: 'CF_TEST_TOKEN',
    };
    await assert.rejects(
      () => reconcileDeployment(base, null, 'release-a'),
      (error: unknown) =>
        error instanceof DeploymentError && error.code === 'TARGET_INVALID',
    );
    assert.equal(calls, 0);
    const result = await reconcileDeployment(
      { ...base, branch: 'main' },
      null,
      'release-a',
    );
    assert.equal(result.state, 'unknown');
    assert.match(result.error || '', /身份/);
  } finally {
    globalThis.fetch = original;
    delete process.env.CF_TEST_TOKEN;
  }
});
test('EdgeOne预览拒绝生产环境或已用于生产的部署', async () => {
  const original = globalThis.fetch;
  process.env.EO_TEST_TOKEN = 'test-only';
  globalThis.fetch = async (input, init) => {
    assert.equal(String(input), 'https://pages-api.cloud.tencent.com/v1');
    const action = JSON.parse(String(init?.body)).Action;
    const data =
      action === 'DescribePagesProjects'
        ? {
            Projects: [
              {
                Name: 'sedge-test',
                Provider: 'Upload',
                ProjectId: 'project-a',
                PresetDomain: 'preview.edgeone.cool',
                IsTld: 1,
              },
            ],
          }
        : {
            Deployments: [
              {
                DeploymentId: 'deployment-a',
                Status: 'Success',
                Env: 'Production',
                UsedInProd: true,
                PreviewUrl: 'https://preview.edgeone.cool',
              },
            ],
          };
    return Response.json({ Code: 0, Data: { Response: data } });
  };
  try {
    const result = await reconcileDeployment(
      {
        id: 'eo-preview',
        provider: 'edgeone',
        projectName: 'sedge-test',
        projectId: 'project-a',
        environment: 'preview',
        tokenEnv: 'EO_TEST_TOKEN',
      },
      'deployment-a',
      'release-a',
    );
    assert.equal(result.state, 'unknown');
    assert.match(result.error || '', /身份/);
  } finally {
    globalThis.fetch = original;
    delete process.env.EO_TEST_TOKEN;
  }
});
test('Cloudflare删除API成功后仍需核对历史正文，API已404时只重查访问', async () => {
  const original = globalThis.fetch;
  process.env.CF_TEST_TOKEN = 'test-only';
  const target = {
    id: 'cf-cleanup',
    provider: 'cloudflare-pages' as const,
    projectName: 'sedge-test',
    environment: 'production' as const,
    branch: 'main',
    accountId: '0'.repeat(32),
    tokenEnv: 'CF_TEST_TOKEN',
  };
  const proof = {
    url: 'https://old.sedge-test.pages.dev',
    paths: [
      '/article',
      '/article/',
      '/article/index.html',
      '/',
      '/pagefind/content.pf_fragment',
    ],
  };
  let apiGone = false;
  let markerGone = false;
  let articleGone = false;
  let indexGone = false;
  let searchGone = false;
  let deletes = 0;
  const visited: string[] = [];
  globalThis.fetch = async (input, init) => {
    const url = new URL(String(input));
    if (url.hostname === 'api.cloudflare.com') {
      if (init?.method === 'DELETE') {
        deletes++;
        apiGone = true;
        return Response.json({ success: true, result: null });
      }
      if (url.pathname.endsWith('/deployments/deployment-a'))
        return apiGone
          ? Response.json({ success: false }, { status: 404 })
          : Response.json({
              success: true,
              result: {
                 url: proof.url,
                 environment: 'production',
                 is_skipped: false,
                 deployment_trigger: {
                   metadata: {
                     commit_message: 'sedge:release-a',
                     branch: 'main',
                   },
                 },

              },
            });
      return Response.json({
        success: true,
        result: { canonical_deployment: { id: 'new' } },
      });
    }
    assert.equal(url.origin, proof.url);
    visited.push(url.pathname);
    if (url.pathname === '/release.json')
      return new Response(markerGone ? '' : '{"releaseId":"release-a"}', {
        status: markerGone ? 404 : 200,
      });
    if (url.pathname === '/article') return new Response('', { status: 404 });
    if (url.pathname === '/article/index.html' || url.pathname === '/')
      return new Response(indexGone ? '' : 'withdrawn article index', {
        status: indexGone ? 404 : 200,
      });
    if (url.pathname.startsWith('/pagefind/'))
      return new Response(searchGone ? '' : 'withdrawn article search', {
        status: searchGone ? 404 : 200,
      });
    return new Response(articleGone ? '' : 'withdrawn article', {
      status: articleGone ? 410 : 200,
    });
  };
  try {
    assert.equal(
      (await removeDeployment(target, 'deployment-a', 'release-a', proof))
        .state,
      'unknown',
    );
    assert.equal(deletes, 1);
    markerGone = true;
    assert.equal(
      (await removeDeployment(target, 'deployment-a', 'release-a', proof))
        .state,
      'unknown',
    );
    assert.ok(visited.includes('/article/'));
    articleGone = true;
    assert.equal(
      (await removeDeployment(target, 'deployment-a', 'release-a', proof))
        .state,
      'unknown',
    );
    indexGone = true;
    assert.equal(
      (await removeDeployment(target, 'deployment-a', 'release-a', proof))
        .state,
      'unknown',
    );
    searchGone = true;
    assert.equal(
      (await removeDeployment(target, 'deployment-a', 'release-a', proof))
        .state,
      'deleted',
    );
    assert.equal(deletes, 1);
    assert.equal(
      (await removeDeployment(target, 'deployment-a', 'release-a')).state,
      'unknown',
    );
  } finally {
    globalThis.fetch = original;
    delete process.env.CF_TEST_TOKEN;
  }
});
test('指定EdgeOne历史部署缺少PreviewUrl时禁止读取当前站', async () => {
  const { readDeploymentResource } =
    await import('../packages/publisher/src/index.ts');
  const original = globalThis.fetch;
  process.env.EO_TEST_TOKEN = 'test-only';
  globalThis.fetch = async (input, init) => {
    assert.equal(String(input), 'https://pages-api.cloud.tencent.com/v1');
    const action = JSON.parse(String(init?.body)).Action;
    const data =
      action === 'DescribePagesProjects'
        ? {
            Projects: [
              {
                Name: 'sedge-test',
                Provider: 'Upload',
                ProjectId: 'project-a',
                PresetDomain: 'current.edgeone.cool',
                IsTld: 1,
              },
            ],
          }
        : {
            Deployments: [
              {
                DeploymentId: 'old',
                Status: 'Success',
                Env: 'Production',
                UsedInProd: true,
              },
            ],
          };
    return Response.json({ Code: 0, Data: { Response: data } });
  };
  try {
    await assert.rejects(
      () =>
        readDeploymentResource(
          {
            id: 'eo-missing',
            provider: 'edgeone',
            projectName: 'sedge-test',
            projectId: 'project-a',
            environment: 'production',
            tokenEnv: 'EO_TEST_TOKEN',
          },
          '/release.json',
          'old',
        ),
      (error: unknown) =>
        error instanceof DeploymentError && error.code === 'RESOURCE_ORIGIN',
    );
  } finally {
    globalThis.fetch = original;
    delete process.env.EO_TEST_TOKEN;
  }
});
test('恢复目录已完成但manifest尚未改名的构建，不覆盖冻结包', async () => {
  const { buildRelease } = await import('../packages/publisher/src/index.ts');
  const bundle = JSON.parse(
    await (
      await import('node:fs/promises')
    ).readFile(
      new URL('./fixtures/content/bundle.json', import.meta.url),
      'utf8',
    ),
  );
  const dir = await mkdtemp(join(tmpdir(), 'sedge-resume-'));
  try {
    await writeFile(join(dir, 'index.html'), '已冻结');
    const files = await inventory(dir);
    const manifest = {
      schemaVersion: 1,
      releaseId: bundle.releaseId,
      generation: bundle.generation,
      bundleSha256: sha256(JSON.stringify(bundle)),
      files,
      sha256: sha256(JSON.stringify(files)),
    };
    await writeFile(`${dir}.manifest.pending.json`, JSON.stringify(manifest));
    const result = await buildRelease(bundle, dir);
    assert.equal(result.manifest.sha256, manifest.sha256);
    const reused = await buildRelease(bundle, dir);
    assert.equal(reused.manifest.sha256, manifest.sha256);
    bundle.settings.title = '另一内容包';
    await assert.rejects(() => buildRelease(bundle, dir), /不属于/);
  } finally {
    await rm(dir, { recursive: true, force: true });
    await rm(`${dir}.manifest.json`, { force: true });
    await rm(`${dir}.manifest.pending.json`, { force: true });
  }
});
test('EdgeOne在服务端Cookie中使用临时凭据，核对结果不含凭据', async () => {
  const { readDeploymentResource, redactProviderDiagnostic } =
    await import('../packages/publisher/src/index.ts');
  const original = globalThis.fetch;
  process.env.EO_TEST_TOKEN = 'test-account-token';
  let sawCookie = false;
  globalThis.fetch = async (input, init) => {
    const url = String(input);
    if (url.endsWith('/v1')) {
      const action = JSON.parse(String(init?.body)).Action;
      const data =
        action === 'DescribePagesProjects'
          ? {
              Projects: [
                {
                  Name: 'sedge-test',
                  Provider: 'Upload',
                  ProjectId: 'project-a',
                  PresetDomain: 'test.edgeone.cool',
                  IsTld: 0,
                },
              ],
            }
          : action === 'DescribePagesDeployments'
            ? {
                Deployments: [
                  {
                     DeploymentId: 'deployment-a',
                     Status: 'Success',
                     Env: 'Production',
                     UsedInProd: true,
                     PreviewUrl: 'https://test.edgeone.cool',

                  },
                ],
              }
            : { Token: 'temporary-test-token', Timestamp: 123 };
      return new Response(
        JSON.stringify({ Code: 0, Data: { Response: data } }),
      );
    }
    assert.equal(url, 'https://test.edgeone.cool/release.json');
    sawCookie =
      new Headers(init?.headers).get('cookie') ===
      'eo_token=temporary-test-token; eo_time=123';
    return new Response(JSON.stringify({ releaseId: 'release-a' }), {
      headers: {
        'content-type': 'application/json',
        'set-cookie': 'eo_token=temporary-test-token',
      },
    });
  };
  try {
    const target = {
      id: 'eo-cookie-test',
      provider: 'edgeone' as const,
      projectName: 'sedge-test',
      projectId: 'project-a',
      environment: 'production' as const,
      tokenEnv: 'EO_TEST_TOKEN',
    };
    const result = await reconcileDeployment(
      target,
      'deployment-a',
      'release-a',
    );
    assert.equal(result.state, 'succeeded');
    const resource = await readDeploymentResource(
      target,
      '/release.json',
      'deployment-a',
    );
    assert.equal(resource.status, 200);
    assert.equal(resource.headers['set-cookie'], undefined);
    assert.equal(sawCookie, true);
    assert.equal(
      JSON.stringify(result).includes('temporary-test-token'),
      false,
    );
    assert.equal(
      redactProviderDiagnostic(
        'Bearer test-account-token and eo_token=private',
        ['test-account-token'],
      ).includes('test-account-token'),
      false,
    );
  } finally {
    globalThis.fetch = original;
    delete process.env.EO_TEST_TOKEN;
  }
});
