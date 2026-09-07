import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as vue from 'vue';
import { AssetRescanInputSchema } from '@sedge/contracts';
import { ApiFailure } from '../src/api.ts';

async function harness(existingId?: string) {
  const source = (await readFile(new URL('../src/components/AssetScanControls.vue', import.meta.url), 'utf8')).match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1];
  const props = vue.reactive({ asset: { id: randomUUID(), revision: 1, scanState: 'clean', versions: [{state:'ready'}], rescanJobId: existingId }, jobs: [] });
  const current = vue.ref({accountId:'owner-a', role:'owner', username:'owner'});
  const stored = new Map<string,string>(), calls: any[] = [], events: string[] = [], reads: string[] = [];
  const exports: any = {}, cleanups: (()=>void)[] = [];
  let send: (path: string, input: any)=>Promise<any> = async () => ({id:'rescan-one', state:'clean'});
  const scope = vue.effectScope();
  scope.run(() => runInNewContext(ts.transpileModule(source + '\nObject.assign(exports,{policy,pending,busy,error,scan,load,submit});', {compilerOptions:{module:ts.ModuleKind.CommonJS,target:ts.ScriptTarget.ES2023}}).outputText, {
    exports, defineProps:()=>props, defineEmits:()=> (name:string)=>events.push(name), crypto:{randomUUID},
    sessionStorage:{getItem:(key:string)=>stored.get(key)||null,setItem:(key:string,value:string)=>stored.set(key,value),removeItem:(key:string)=>stored.delete(key)},
    setTimeout,clearTimeout,
    require:(name:string)=> name==='vue' ? {...vue,onBeforeUnmount:(fn:()=>void)=>cleanups.push(fn)} : name==='@sedge/contracts' ? {AssetRescanInputSchema} : name==='../api' ? {
      session:current,ApiFailure,
      api:async(path:string)=> {reads.push(path);return path==='/admin/scan-policy'?{revision:7,enabled:true}:{id:existingId||'rescan-one',state:'clean'}},
      send:async(path:string,_method:string,input:any)=>{calls.push({path,input});return send(path,input)},
    } : {},
  }));
  await exports.load();
  return {...exports, props,current,stored,calls,events,reads,setSend:(fn:typeof send)=>{send=fn},dispose:()=>{scope.stop();for(const fn of cleanups)fn()}};
}
test('unknown rescan submission reuses its operation across changed source revision',async()=>{
 const h=await harness();try{
  h.setSend(async()=>{throw new ApiFailure(0,'NETWORK','offline')});
  await h.submit('rescan');assert.ok(h.pending.value);const operation=h.calls[0].input.operationId;
  h.props.asset.revision=2;
  h.setSend(async()=>({id:'rescan-one',state:'clean'}));await h.submit('rescan');
  assert.equal(h.calls[1].input.operationId,operation);assert.equal(h.calls[1].input.baseRevision,1);
  assert.equal(h.pending.value,undefined);assert.ok(h.events.includes('changed'));
 }finally{h.dispose()}
});
test('reopening a known rescan reads its status without submitting another scan',async()=>{
 const h=await harness('existing-scan');try{
  assert.ok(h.reads.includes('/admin/asset-rescans/existing-scan'));assert.equal(h.calls.length,0);assert.equal(h.scan.value.state,'clean');assert.equal(h.events.length,0);
 }finally{h.dispose()}
});
test('late reply from another asset cannot populate the new detail panel',async()=>{
 const h=await harness();try{
  let resolve!: (value:any)=>void;
  h.setSend(()=>new Promise(done=>{resolve=done}));const request=h.submit('rescan');
  await Promise.resolve();h.props.asset.id=randomUUID();await vue.nextTick();await h.load();
  resolve({id:'old-asset-scan',state:'queued'});await request;
  assert.equal(h.scan.value,undefined);assert.equal(h.pending.value,undefined);assert.ok(!h.reads.includes('/admin/asset-rescans/old-asset-scan'));
 }finally{h.dispose()}
});
