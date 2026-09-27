import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { createRequire } from 'node:module';
import {
  inventory,
  sha256,
  deployArtifact,
  readDeploymentResource,
  DeploymentError,
} from '../packages/publisher/src/index.ts';

const require = createRequire(import.meta.url);
// The publisher loads the vendor SDK through createRequire, so the module cache
// is the only seam that keeps this test offline.
function stubCos() {
  const path = require.resolve('cos-nodejs-sdk-v5');
  const original = require.cache[path];
  const calls = {
    puts: [] as string[],
    deletes: [] as string[][],
    deleteError: null as Error | null,
  };
  class FakeCos {
    putObject(params: { Key: string }, done: (error: unknown) => void) {
      calls.puts.push(params.Key);
      setImmediate(() => done(null));
    }
    deleteMultipleObject(
      params: { Objects: { Key: string }[] },
      done: (error: unknown, data?: unknown) => void,
    ) {
      calls.deletes.push(params.Objects.map((object) => object.Key));
      setImmediate(() =>
        calls.deleteError
          ? done(calls.deleteError)
          : done(null, { statusCode: 200 }),
      );
    }
  }
  require.cache[path] = {
    id: path,
    filename: path,
    loaded: true,
    exports: FakeCos,
    children: [],
    paths: [],
  } as unknown as NodeModule;
  return {
    calls,
    restore() {
      if (original) require.cache[path] = original;
      else delete require.cache[path];
    },
  };
}

async function artifact(releaseId: string) {
  const directory = await mkdtemp(join(tmpdir(), 'sedge-eo-temp-'));
  await mkdir(join(directory, 'assets'));
  for (const [name, body] of [
    ['index.html', '<h1>正文</h1>'],
    ['release.json', JSON.stringify({ schemaVersion: 1, releaseId })],
    ['assets/app.js', 'export const answer = 42;'],
  ] as const)
    await writeFile(join(directory, name), body);
  const files = await inventory(directory);
  await writeFile(
    `${directory}.manifest.json`,
    JSON.stringify({ releaseId, files, sha256: sha256(JSON.stringify(files)) }),
  );
  return directory;
}

const target = {
  id: 'eo-temp',
  provider: 'edgeone' as const,
  projectName: 'sedge-test',
  projectId: 'project-a',
  environment: 'preview' as const,
  tokenEnv: 'EO_TEMP_TEST_TOKEN',
};

function edgeOneFetch(
  onDeploy: (payload: Record<string, any>) => Response,
  state: { tempPath?: string } = {},
) {
  return async (input: any, init: any) => {
    assert.equal(String(input), 'https://pages-api.cloud.tencent.com/v1');
    const payload = JSON.parse(String(init?.body));
    if (payload.Action === 'DescribePagesProjects')
      return Response.json({
        Code: 0,
        Data: {
          Response: {
            Projects: [
              {
                Name: 'sedge-test',
                Provider: 'Upload',
                ProjectId: 'project-a',
                PresetDomain: 'test.edgeone.cool',
                IsTld: 1,
              },
            ],
          },
        },
      });
    if (payload.Action === 'DescribePagesCosTempToken')
      return Response.json({
        Code: 0,
        Data: {
          Response: {
            Credentials: {
              TmpSecretId: 'temporary-id',
              TmpSecretKey: 'temporary-key',
              Token: 'temporary-session',
            },
            Bucket: 'bucket-1250000000',
            Region: 'ap-shanghai',
            TargetPath: 'pages/upload',
          },
        },
      });
    state.tempPath = payload.TempBucketPath;
    assert.equal(payload.ProjectId, 'project-a');
    return onDeploy(payload);
  };
}

test('EdgeOne提交被确定性拒绝时只清理本次临时前缀', async () => {
  const cos = stubCos();
  const original = globalThis.fetch;
  const errors: string[] = [];
  const log = console.error;
  console.error = (value: unknown) => errors.push(String(value));
  const state: { tempPath?: string } = {};
  process.env.EO_TEMP_TEST_TOKEN = 'test-only';
  globalThis.fetch = edgeOneFetch(
    () => new Response(JSON.stringify({ Code: 0 }), { status: 403 }),
    state,
  );
  const directory = await artifact('release-a');
  try {
    await assert.rejects(
      () => deployArtifact(target, directory, 'release-a'),
      (error: unknown) =>
        error instanceof DeploymentError && error.code === 'PROVIDER_HTTP_403',
    );
    assert.equal(cos.calls.puts.length, 3);
    assert.equal(cos.calls.deletes.length, 1);
    const [batch] = cos.calls.deletes;
    assert.equal(batch!.length, 3);
    assert.ok(state.tempPath);
    for (const key of batch!)
      assert.ok(
        key.startsWith(`${state.tempPath}/`),
        `键必须限定在本次前缀：${key}`,
      );
    assert.deepEqual([...batch!].sort(), [...cos.calls.puts].sort());
    // 清理失败不得改变原错误语义，也不得抛出清理异常。
    cos.calls.deleteError = new Error('COS unavailable');
    await assert.rejects(
      () => deployArtifact(target, directory, 'release-a'),
      (error: unknown) =>
        error instanceof DeploymentError && error.code === 'PROVIDER_HTTP_403',
    );
    assert.equal(errors.length, 1);
    assert.equal(
      errors.join('').includes('temporary-key') ||
        errors.join('').includes('test-only') ||
        errors.join('').includes('COS unavailable'),
      false,
    );
  } finally {
    console.error = log;
    globalThis.fetch = original;
    delete process.env.EO_TEMP_TEST_TOKEN;
    cos.restore();
    await rm(directory, { recursive: true, force: true });
    await rm(`${directory}.manifest.json`, { force: true });
  }
});

test('EdgeOne结果未知时保留临时对象交人工核对', async () => {
  const cos = stubCos();
  const original = globalThis.fetch;
  process.env.EO_TEMP_TEST_TOKEN = 'test-only';
  const directory = await artifact('release-a');
  try {
    globalThis.fetch = edgeOneFetch(() => new Response('', { status: 503 }));
    const unreachable = await deployArtifact(target, directory, 'release-a');
    assert.equal(unreachable.state, 'unknown');
    assert.equal(cos.calls.deletes.length, 0);
    globalThis.fetch = edgeOneFetch(() => Response.json({ Code: 0 }));
    const missingId = await deployArtifact(target, directory, 'release-a');
    assert.equal(missingId.state, 'unknown');
    assert.equal(cos.calls.deletes.length, 0);
    assert.equal(cos.calls.puts.length, 6);
  } finally {
    globalThis.fetch = original;
    delete process.env.EO_TEMP_TEST_TOKEN;
    cos.restore();
    await rm(directory, { recursive: true, force: true });
    await rm(`${directory}.manifest.json`, { force: true });
  }
});

test('EdgeOne访问凭据缓存有界且保留命中语义', async () => {
  const original = globalThis.fetch;
  process.env.EO_TEMP_TEST_TOKEN = 'test-only';
  let tokens = 0;
  const targets = Array.from({ length: 70 }, (_, index) => ({
    ...target,
    id: `eo-cookie-${index}`,
    projectUrl: `https://cookie-${index}.edgeone.cool`,
  }));
  globalThis.fetch = async (input: any, init: any) => {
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
                  PresetDomain: 'test.edgeone.cool',
                  IsTld: 0,
                },
              ],
            },
          },
        });
      tokens++;
      return Response.json({
        Code: 0,
        Data: { Response: { Token: 'temporary-test-token', Timestamp: 1 } },
      });
    }
    const cookie = new Headers(init?.headers).get('cookie');
    assert.equal(cookie, 'eo_token=temporary-test-token; eo_time=1');
    return new Response(JSON.stringify({ releaseId: 'release-a' }), {
      status: 200,
    });
  };
  try {
    for (const value of targets) {
      const resource = await readDeploymentResource(value, '/release.json');
      assert.equal(resource.status, 200);
    }
    assert.equal(tokens, targets.length);
    // 同一个目标重复读取继续命中缓存。
    for (const value of [targets[0]!, targets[69]!])
      await readDeploymentResource(value, '/release.json');
    assert.equal(tokens, targets.length + 1);
  } finally {
    globalThis.fetch = original;
    delete process.env.EO_TEMP_TEST_TOKEN;
  }
});
