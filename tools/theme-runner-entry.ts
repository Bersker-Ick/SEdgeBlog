import { writeFile } from 'node:fs/promises';
import {
  runtimeDigest,
  RUNTIME_NODE_VERSION,
  installThemeArchive,
  ThemeError,
} from '../packages/theme-tools/src/index.ts';
import {
  validateBuildInput,
  executeSiteBuild,
  collectArtifact,
  validateArtifactFiles,
} from '../packages/theme-tools/src/build.ts';
import { writeZip, ARTIFACT_LIMITS } from '../packages/theme-tools/src/zip.ts';

// This entry point is fixed by the builder image. The host service supplies no arbitrary command.
async function main() {
  if (
    process.versions.node !== RUNTIME_NODE_VERSION ||
    process.getuid?.() !== 1000
  )
    throw new ThemeError(
      'THEME_RUNTIME_INVALID',
      'builder 的 Node.js 版本或用户身份不匹配',
    );
  if (process.argv[2] === '--describe') {
    process.stdout.write(
      JSON.stringify({
        schemaVersion: 1,
        runtimeDigest: runtimeDigest(),
        nodeVersion: process.versions.node,
        profile: 'astro-static-v1',
      }),
    );
    return;
  }
  if (process.argv.length > 2)
    throw new ThemeError('THEME_RUNNER_PROTOCOL', 'builder 不接受自定义命令');
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const chunk of process.stdin) {
    size += chunk.length;
    if (size > 48 * 1024 * 1024)
      throw new ThemeError('THEME_BUILD_INPUT', '构建输入超过限制');
    chunks.push(Buffer.from(chunk));
  }
  const input = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  if (
    input.schemaVersion !== 1 ||
    typeof input.archiveBase64 !== 'string' ||
    !/^[A-Za-z0-9+/]*={0,2}$/.test(input.archiveBase64)
  )
    throw new ThemeError('THEME_RUNNER_PROTOCOL', '构建协议格式无效');
  validateBuildInput(input.bundle);
  const theme = await installThemeArchive(
    Buffer.from(input.archiveBase64, 'base64'),
    '/work/themes',
  );
  const result = await executeSiteBuild(
    input.bundle,
    theme.directory,
    '/work/job',
  );
  const files = await collectArtifact(result.directory);
  validateArtifactFiles(files, input.bundle);
  const archive = writeZip(files, true);
  if (archive.length > ARTIFACT_LIMITS.archive)
    throw new ThemeError('THEME_OUTPUT_SIZE', '静态产物归档超过允许范围');
  process.stdout.write(archive);
}
main().catch(async (error: unknown) => {
  const code = error instanceof ThemeError ? error.code : 'THEME_BUILD_FAILED';
  const message = error instanceof ThemeError ? error.message : '主题构建失败';
  if (error && typeof error === 'object' && 'buildLog' in error)
    process.stderr.write(String(error.buildLog).slice(0, 1000000));
  process.stderr.write(`\n${JSON.stringify({ error: { code, message } })}\n`);
  process.exitCode = 1;
});
