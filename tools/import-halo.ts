import {readFile,writeFile,mkdir} from 'node:fs/promises';
import {resolve,join,basename} from 'node:path';
import {createHash} from 'node:crypto';
import matter from 'gray-matter';
import {ContentInputSchema} from '@sedge/contracts';
import {openDb,now} from '../apps/server/src/db.ts';
import {saveContent,getContent,type ContentRow} from '../apps/server/src/content.ts';
const args=process.argv.slice(2),flag=(n:string)=>args[args.indexOf(n)+1];
if(!args.includes('--inventory'))throw new Error('Usage: import:halo -- --inventory inventory.json [--apply]; imports as drafts only');
const inventory=JSON.parse(await readFile(resolve(flag('--inventory')),'utf8'));
const source=resolve(inventory.source);const apply=args.includes('--apply');const db=apply?openDb():null;
const report:any={at:now(),mode:apply?'draft-import':'dry-run',records:[]};
for(const record of inventory.records){
 const file=join(source,record.filename);if(basename(record.filename)!==record.filename)throw new Error('Invalid source path');
 const bytes=await readFile(file);const digest=createHash('sha256').update(bytes).digest('hex');if(digest!==record.sha256)throw new Error('Source checksum changed: '+record.filename);
 let body=bytes.toString('utf8');let meta:any={};
 if(record.format==='markdown'){let parsed;try{parsed=matter(body);}catch{const header=/^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/.exec(body);const title=header&&/^title:\s*(.+:\s*)$/m.exec(header[1]);if(!title||/^['"]/.test(title[1]))throw new Error('Unrecognized frontmatter');parsed=matter(body.replace(header![1],header![1].replace(title[0],`title: ${JSON.stringify(title[1].trim())}`)));}body=parsed.content;meta=parsed.data;}
 const key='halo:'+String(record.metadata?.legacyId||record.filename);const existing=db?.prepare('SELECT * FROM contents WHERE source_key=?').get(key) as ContentRow|undefined;
 if(existing?.source_hash===digest){db!.prepare('INSERT OR IGNORE INTO import_sources VALUES(?,?,?,?,?)').run(key,record.filename,digest,bytes,now());report.records.push({filename:record.filename,id:existing.id,status:'unchanged'});continue;}
 if(existing&&existing.revision!==existing.import_revision){report.records.push({filename:record.filename,id:existing.id,status:'conflict-local-edits'});continue;}
 const asList=(v:unknown)=>Array.isArray(v)?v.map(String):typeof v==='string'?[v]:[];
 const data={title:String(record.publicMatch?.title||record.metadata?.title||basename(record.filename).replace(/\.(md|html)$/,'')),path:record.publicMatch?.route||record.metadata?.permalink||'/drafts/'+digest.slice(0,16),kind:'post' as const,format:record.format,body,excerpt:'',tags:asList(meta.tags),categories:asList(meta.categories),cover:typeof meta.cover==='string'?meta.cover:'',publishedAt:record.publicMatch?.publishedAt?new Date(record.publicMatch.publishedAt).toISOString():null,commentEnabled:true,license:'CC BY-NC-SA 4.0',...(existing?{baseRevision:existing.revision}:{})};
 ContentInputSchema.parse(data);
 if(db){const content=db.transaction(()=>{const c=saveContent(db,data,existing?.id);db.prepare('INSERT OR REPLACE INTO import_sources VALUES(?,?,?,?,?)').run(key,record.filename,digest,bytes,now());db.prepare('UPDATE contents SET source_key=?,source_hash=?,import_revision=? WHERE id=?').run(key,digest,c.revision,c.id);return c;})();report.records.push({filename:record.filename,id:content.id,status:'draft-imported',observedPublic:!!record.publicMatch,path:data.path});}
 else report.records.push({filename:record.filename,status:'ready',observedPublic:!!record.publicMatch,path:data.path});
}
if(db)db.close();await mkdir('.local/migration',{recursive:true,mode:0o700});await writeFile('.local/migration/import-report.json',JSON.stringify(report,null,2),{mode:0o600});console.log(JSON.stringify({mode:report.mode,records:report.records.length,counts:report.records.reduce((a:any,r:any)=>(a[r.status]=(a[r.status]||0)+1,a),{})}));
