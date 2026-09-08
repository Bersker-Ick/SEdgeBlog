import { bodyMediaReferences } from '../packages/render/src/media-references.ts';
import { runWarmRenderer } from './executor-warm.ts';
import { readFile, writeFile } from 'node:fs/promises';
import { receiveExecutorInput, sendExecutorOutput } from './executor-io.ts';
import { RUNTIME_NODE_VERSION, runtimeDigest, installThemeArchive, ThemeError } from '../packages/theme-tools/src/index.ts';
import { validateBuildInput, executeSiteBuild, collectArtifact, validateArtifactFiles } from '../packages/theme-tools/src/build.ts';
import { writeZip } from '../packages/theme-tools/src/zip.ts';
import { renderContent } from '../packages/render/src/index.ts';

async function main() {
  if (process.versions.node !== RUNTIME_NODE_VERSION || process.getuid?.() !== 1000)
    throw new Error('EXECUTOR_RUNTIME_INVALID');
  if (process.argv[2] === '--describe' && process.argv.length === 3) {
    const release = JSON.parse(await readFile(new URL('./release.json', import.meta.url), 'utf8'));
    if (!release || !/^(development|[0-9]+\.[0-9]+\.[0-9]+(?:-rc\.[0-9]+)?)$/.test(release.releaseVersion) || !/^(unknown|[a-f0-9]{40})$/.test(release.commit)) throw new Error('EXECUTOR_RELEASE_INVALID');
    process.stdout.write(JSON.stringify({ schemaVersion: 2, releaseVersion: release.releaseVersion, commit: release.commit, runtimeDigest: runtimeDigest(), nodeVersion: process.versions.node, profile: 'astro-static-v1', architecture: process.arch })); return;
  }
  if (process.argv.length > 2) throw new Error('EXECUTOR_RUNTIME_INVALID');
  if (process.env.SEDGE_EXECUTOR_MODE === 'warm') { await runWarmRenderer(); return; }
  const manifest = await receiveExecutorInput(process.stdin, '/work/input');
  const output = '/work/result';
  if (manifest.kind === 'render') {
    const input = JSON.parse(await readFile('/work/input/render.json', 'utf8'));
    if (!['markdown', 'html'].includes(input.format) || typeof input.body !== 'string' || Array.from(input.body).length > 2_000_000)
      throw new Error('EXECUTOR_RENDER_INPUT');
    await writeFile(output, JSON.stringify(input.operation === 'media-references' ? { urls: [...bodyMediaReferences(input.format, input.body)] } : await renderContent(input.format, input.body, { siteUrl: input.siteUrl, mediaManifest: input.mediaManifest })), { flag: 'wx', mode: 0o600 });
  } else if (manifest.kind === 'theme-inspect') {
    const theme = await installThemeArchive(await readFile('/work/input/theme.zip'), '/work/themes');
    await writeFile(output, JSON.stringify({ schemaVersion: 1, packageDigest: theme.packageDigest, manifest: theme.manifest, settingsSchema: theme.settingsSchema, runtimeDigest: runtimeDigest() }), { flag: 'wx', mode: 0o600 });
  } else if (manifest.kind === 'build') {
    const bundle = JSON.parse(await readFile('/work/input/bundle.json', 'utf8'));
    validateBuildInput(bundle);
    const theme = await installThemeArchive(await readFile('/work/input/theme.zip'), '/work/themes');
    const result = await executeSiteBuild(bundle, theme.directory, '/work/job');
    const files = await collectArtifact(result.directory);
    validateArtifactFiles(files, bundle);
    await writeFile(output, writeZip(files, true), { flag: 'wx', mode: 0o600 });
  }
  else throw new Error('EXECUTOR_INPUT_KIND');
  await sendExecutorOutput(output, process.stdout);
}
main().catch((error: unknown) => {
  // Never serialize native errors, input data or environment into task logs.
  const code = error instanceof ThemeError ? error.code : 'EXECUTOR_FAILED';
  process.stderr.write(JSON.stringify({ error: { code } }) + '\n');
  process.exitCode = 1;
});
