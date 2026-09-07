import { writeFile } from 'node:fs/promises';
import { capacityReportsForFiles } from '../../packages/publisher/src/storage-preflight.ts';

const targets: any[] = [
  { projectName: 'test-site', id: 'cf-test', provider: 'cloudflare-pages', accountId: 'a'.repeat(32), environment: 'preview', branch: 'capacity-test' },
  { id: 'eo-test', environment: 'preview', projectName: 'test-site', provider: 'edgeone', projectId: 'project-test', region: 'global' },
];
const specifications = [
  { name: 'empty', files: [] },
  { name: 'small', files: [{ path: 'index.html', bytes: 100 }] },
  { name: 'file-80', files: [{ path: 'A.bin', bytes: 20 * 1024 * 1024 }, { path: 'a.bin', bytes: 20 * 1024 * 1024 }] },
  { name: 'file-90', files: [{ path: 'large.bin', bytes: 23_592_960 }] },
  { name: 'file-exact', files: [{ path: 'large.bin', bytes: 25 * 1024 * 1024 }] },
  { name: 'file-over', files: [{ path: 'large.bin', bytes: 25 * 1024 * 1024 + 1 }] },
  { name: 'count-80', count: 12000, bytes: 1 },
  { name: 'count-90', count: 13500, bytes: 1 },
  { name: 'count-over', count: 20001, bytes: 1 },
  { name: 'total-80', count: 8, bytes: 16 * 1024 * 1024 },
  { name: 'total-90', count: 9, bytes: 16 * 1024 * 1024 },
  { name: 'total-over', count: 11, bytes: 16 * 1024 * 1024 },
  { name: 'disk-low', files: [{ path: 'index.html', bytes: 100 }], availableDiskBytes: 199 },
  { name: 'disk-exact', files: [{ path: 'index.html', bytes: 100 }], availableDiskBytes: 200 },
  { name: 'media', files: [{ path: '_media/v/movie.mp4', bytes: 100 }, { path: '_media/v/image.webp', bytes: 200 }] },
  { name: 'input-stage', files: [{ path: '_media/v/movie.mp4', bytes: 30 * 1024 * 1024 }], stage: 'input' as const },
];
const vectors = specifications.map((spec: any) => {
  const files = (spec.files || Array.from({length: spec.count}, (_, i) => ({path: `file-${String(i).padStart(5, '0')}.bin`, bytes: spec.bytes}))).map((f: any) => ({...f, sha256: 'b'.repeat(64)}));
  const reports = capacityReportsForFiles(files, targets, { artifactSha256: 'a'.repeat(64), ...(spec.stage ? {stage: spec.stage} : {}), ...(spec.availableDiskBytes !== undefined ? {availableDiskBytes: spec.availableDiskBytes} : {}) }).map(({checkedAt, ...report}) => report);
  return { ...spec, targets, reports };
});
await writeFile(new URL('../../tests/fixtures/migration/capacity-vectors.json', import.meta.url), JSON.stringify(vectors,null,2)+'\n');
console.log(`exported ${vectors.length} capacity vectors`);
