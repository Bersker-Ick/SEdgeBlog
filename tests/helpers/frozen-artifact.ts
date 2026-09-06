import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { ContentBundle } from '@sedge/contracts';
import { inventory, sha256, type BuiltArtifact } from '@sedge/publisher';
/** Small persisted artifact for worker lifecycle tests; this does not test Astro. */
export async function frozenTestArtifact(
  bundle: ContentBundle,
  directory: string,
): Promise<BuiltArtifact> {
  await mkdir(directory, { recursive: true });
  await writeFile(
    join(directory, 'index.html'),
    `<h1>${bundle.generation}</h1>`,
  );
  const files = await inventory(directory);
  const manifest = {
    schemaVersion: 1 as const,
    releaseId: bundle.releaseId,
    generation: bundle.generation,
    bundleSha256: sha256(JSON.stringify(bundle)),
    files,
    sha256: sha256(JSON.stringify(files)),
  };
  await writeFile(directory + '.manifest.json', JSON.stringify(manifest));
  return { directory, manifest };
}
