import { readFile, writeFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { extname } from 'node:path';
import { createRequire } from 'node:module';
const require = createRequire(import.meta.url);
const blake3 = require('blake3-wasm');
const source = await readFile('node_modules/wrangler/wrangler-dist/cli.js', 'utf8');
const mime: Record<string,string> = {};
for (const type of ['standard', 'other']) {
  const start = source.indexOf(`mime@3.0.0/node_modules/mime/types/${type}.js\"(exports2, module2)`);
  if(start < 0) throw new Error('Locked Wrangler MIME source changed');
  const tail = source.slice(start);
  const match = /module2\.exports = (\{[^\n]+\});/.exec(tail);
  if(!match) throw new Error('MIME data unavailable');
  for(const [name,extensions] of Object.entries(JSON.parse(match[1]) as Record<string,string[]>))
    for(const extension of extensions) if(!extension.startsWith('*')) { if(mime[extension]) throw new Error('Duplicate MIME extension'); mime[extension]=name; }
}
await writeFile('apps/core-go/internal/providers/mime.generated.json', JSON.stringify({ source: 'Wrangler bundled mime 3.0.0 (MIT)', sourceSha256:createHash('sha256').update(source).digest('hex'), types:mime })+'\n');
const cases = ['index.html','test.JS','.hidden','nested/.hidden','noextension','file.','图像.png','archive.tar.gz'].map((path,i)=>{
 const bytes=Buffer.from([0,255,17,i,10,13,0,200]);
 return {path,base64:bytes.toString('base64'),hash:blake3.hash(bytes.toString('base64')+extname(path).substring(1)).toString('hex').slice(0,32)};
});
await writeFile('apps/core-go/internal/providers/hashes.generated.json',JSON.stringify(cases)+'\n');
