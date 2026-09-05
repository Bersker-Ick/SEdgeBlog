<script setup lang="ts">
import { ref,computed,watch,onMounted,onBeforeUnmount } from 'vue';
import { useRouter,onBeforeRouteLeave,onBeforeRouteUpdate } from 'vue-router';
import { ContentInputSchema,type ContentInput,type AdminContent } from '../../../../packages/contracts/src/index';
import { api,send,ApiFailure,dateText,downloadLocal } from '../api';
import CodeEditor from '../components/CodeEditor.vue';
import Preview from '../components/Preview.vue';
import MediaPicker,{type MediaItem} from '../components/MediaPicker.vue';
import ErrorMessage from '../components/ErrorMessage.vue';
interface Revision {revision:number;createdAt:string;content:ContentInput}
function clone<T>(value:T):T{return JSON.parse(JSON.stringify(value));}
const props=defineProps<{kind:'post'|'page';id?:string}>(),router=useRouter();
const empty=():ContentInput=>({title:'',path:props.kind==='post'?`/archives/${Date.now().toString(36)}`:`/pages/${Date.now().toString(36)}`,kind:props.kind,format:'markdown',body:'',excerpt:'',tags:[],categories:[],cover:'',publishedAt:null,commentEnabled:true,license:'CC BY-NC-SA 4.0'});
const content=ref<ContentInput>(empty()),record=ref<AdminContent|null>(null),baseline=ref(''),revisions=ref<Revision[]>([]);
const loading=ref(false),busy=ref(false),ready=ref(false),error=ref<unknown>(null),message=ref(''),showMedia=ref(false),mobilePanel=ref('edit');
const chosenRevision=ref(0),historical=ref<ContentInput|null>(null),createUnknown=ref(false),editor=ref<InstanceType<typeof CodeEditor>>();
let allowNavigation=false,skipNextLoad=false;
const section=computed(()=>props.kind==='post'?'posts':'pages');
const dirty=computed(()=>ready.value&&JSON.stringify(content.value)!==baseline.value);
const tags=computed({get:()=>content.value.tags.join(', '),set:(v:string)=>content.value.tags=v.split(/[,，]/).map(s=>s.trim()).filter(Boolean)});
const categories=computed({get:()=>content.value.categories.join(', '),set:(v:string)=>content.value.categories=v.split(/[,，]/).map(s=>s.trim()).filter(Boolean)});
const publishDate=computed({get:()=>{if(!content.value.publishedAt)return '';const d=new Date(content.value.publishedAt);return new Date(d.getTime()-d.getTimezoneOffset()*60000).toISOString().slice(0,16);},set:(value:string)=>{content.value.publishedAt=value?new Date(value).toISOString():null;}});
async function load(){if(skipNextLoad){skipNextLoad=false;return;}loading.value=true;ready.value=false;error.value=null;message.value='';historical.value=null;createUnknown.value=false;try{if(props.id){record.value=await api(`/admin/contents/${props.id}`);content.value=clone(record.value!.content);content.value.baseRevision=record.value!.revision;chosenRevision.value=record.value!.revision;revisions.value=await api(`/admin/contents/${props.id}/revisions`);}else{record.value=null;content.value=empty();revisions.value=[];chosenRevision.value=0;}baseline.value=JSON.stringify(content.value);ready.value=true;}catch(e){error.value=e;}finally{loading.value=false;}}
async function save(){if(busy.value||createUnknown.value)return;const result=ContentInputSchema.safeParse(content.value);if(!result.success){error.value=new ApiFailure(400,'VALIDATION','请检查标题、路径和文章信息。',result.error.flatten());return;}busy.value=true;error.value=null;message.value='';const submitted=clone(result.data);try{const saved=await send<AdminContent>(record.value?`/admin/contents/${record.value.id}`:'/admin/contents',record.value?'PUT':'POST',submitted);const wasNew=!record.value;record.value=saved;content.value={...clone(saved.content),baseRevision:saved.revision};baseline.value=JSON.stringify(content.value);chosenRevision.value=saved.revision;message.value='草稿已保存';if(wasNew){skipNextLoad=true;allowNavigation=true;await router.replace(`/${section.value}/${saved.id}`);allowNavigation=false;}revisions.value=await api(`/admin/contents/${saved.id}/revisions`);}catch(e){error.value=e;if(!record.value&&e instanceof ApiFailure&&e.status===0)createUnknown.value=true;}finally{busy.value=false;}}
async function publish(){if(!record.value)return;const detail=dirty.value?'当前未保存的修改不会包含在本次发布中。':'';if(!window.confirm(`发布选中的已保存版本？${detail}`))return;busy.value=true;error.value=null;try{await send('/admin/publish','POST',{selections:[{id:record.value.id,revision:chosenRevision.value}]});message.value='已加入发布队列，可在发布记录查看进度。';record.value.publishedRevision=chosenRevision.value;}catch(e){error.value=e;}finally{busy.value=false;}}
async function withdraw(){if(!record.value||!window.confirm('撤回这篇内容？系统将生成清理发布，包含它的历史版本将禁止回滚。'))return;busy.value=true;error.value=null;try{await send(`/admin/contents/${record.value.id}/withdraw`,'POST');message.value='撤回已加入发布队列，请查看发布记录确认各站点结果。';record.value.withdrawn=true;}catch(e){error.value=e;}finally{busy.value=false;}}
function restore(revision:Revision){if(dirty.value&&!window.confirm('用这个历史版本替换当前未保存的编辑？'))return;content.value={...clone(revision.content),baseRevision:record.value!.revision};historical.value=null;message.value='已载入历史内容，保存后会创建新版本。';}
function insert(item:MediaItem){const url=encodeURI(item.url).replace(/\(/g,'%28').replace(/\)/g,'%29');const name=item.name.replace(/[\[\]<>"']/g,'');const text=content.value.format==='html'?`\n<img src="${url.replace(/&/g,'&amp;').replace(/"/g,'&quot;')}" alt="${name}">\n`:`\n![${name}](${url})\n`;editor.value?.insert(text);showMedia.value=false;}
function downloadDraft(){downloadLocal(`${content.value.title||'未命名草稿'}.${content.value.format==='html'?'html':'md'}`,content.value.body);}
async function reload(){if(dirty.value&&!window.confirm('放弃当前未保存修改，重新读取服务器上的最新版本？'))return;await load();}
function confirmLeave(){return allowNavigation||!dirty.value||window.confirm('还有未保存的修改，确定离开编辑器？');}
function beforeUnload(event:BeforeUnloadEvent){if(dirty.value){event.preventDefault();event.returnValue='';}}
function shortcut(event:KeyboardEvent){if((event.metaKey||event.ctrlKey)&&event.key.toLowerCase()==='s'){event.preventDefault();if(ready.value&&!busy.value)void save();}}
onBeforeRouteLeave(confirmLeave);onBeforeRouteUpdate(confirmLeave);
watch(()=>[props.id,props.kind],load,{immediate:true});
onMounted(()=>{window.addEventListener('beforeunload',beforeUnload);window.addEventListener('keydown',shortcut);});
onBeforeUnmount(()=>{window.removeEventListener('beforeunload',beforeUnload);window.removeEventListener('keydown',shortcut);});
</script>
<template>
  <header class="page-header editor-header"><div><RouterLink class="back-link" :to="`/${section}`">← {{kind==='post'?'文章':'独立页面'}}</RouterLink><h1>{{record?'编辑'+(kind==='post'?'文章':'页面'):(kind==='post'?'写文章':'新建页面')}}</h1></div><div class="actions"><span class="save-state" role="status">{{busy?'正在处理…':dirty?'尚未保存':record?'已保存':''}}</span><button @click="save" :disabled="busy||!ready||createUnknown">保存草稿</button><button class="primary" @click="publish" :disabled="busy||!record||!chosenRevision">发布已保存版本</button></div></header>
  <ErrorMessage :error="error"/><p v-if="message" class="notice" role="status">{{message}} <RouterLink v-if="message.includes('发布')" to="/releases">查看发布记录</RouterLink></p>
  <div v-if="error instanceof ApiFailure&&error.status===409" class="notice"><p>服务器已有更新，你的编辑仍保留在这里。先下载当前正文，再读取最新版本进行合并。</p><div class="actions"><button @click="downloadDraft">下载当前正文</button><button @click="reload">读取最新版本</button></div></div>
  <div v-if="createUnknown" class="notice"><p>新建请求的结果尚未核对。请先下载当前正文，到内容列表查找刚才的草稿，避免重复创建。</p><button @click="downloadDraft">下载当前正文</button><RouterLink :to="`/${section}`">核对内容列表</RouterLink></div>
  <p v-if="loading" role="status">正在读取内容…</p><button v-else-if="!ready" @click="load">重新读取</button>
  <template v-if="ready"><fieldset class="editor-fields" :disabled="busy"><label class="title-field">标题<input v-model="content.title" maxlength="240" placeholder="给这篇内容起个标题"></label>
    <div class="field-row"><label class="grow">公开路径<input v-model="content.path" placeholder="/archives/my-post"></label><label>正文格式<select v-model="content.format"><option value="markdown">Markdown</option><option value="html">HTML 原稿</option></select></label></div>
    <p v-if="content.format==='html'" class="notice">保留 HTML 原稿编辑，切换格式不会自动转换正文。保存会创建新版本，旧版本可从修订记录恢复。</p>
    <div class="editor-tools"><button type="button" @click="showMedia=!showMedia">{{showMedia?'收起媒体':'插入图片'}}</button><button type="button" @click="downloadDraft">下载正文</button><div class="mobile-tabs" aria-label="编辑视图"><button type="button" :aria-pressed="mobilePanel==='edit'" @click="mobilePanel='edit'">编辑</button><button type="button" :aria-pressed="mobilePanel==='preview'" @click="mobilePanel='preview'">预览</button></div></div>
    <MediaPicker v-if="showMedia" selectable @select="insert"/>
    <div :class="['editor-grid',`show-${mobilePanel}`]"><section class="source-panel"><div class="panel-heading"><span>正文</span><span class="muted">{{content.body.length.toLocaleString()}} 字符</span></div><CodeEditor ref="editor" v-model="content.body" :format="content.format" :disabled="busy"/></section><Preview :body="content.body" :format="content.format" :title="content.title"/></div>
    <details class="settings-section"><summary>文章信息</summary><div class="form-grid"><label class="full-width">摘要<textarea v-model="content.excerpt" rows="3" maxlength="1000"/></label><label>分类<input v-model.lazy="categories" placeholder="多个分类以逗号分隔"></label><label>标签<input v-model.lazy="tags" placeholder="多个标签以逗号分隔"></label><label class="full-width">封面图片地址<input v-model="content.cover" type="url" placeholder="https://"></label><label>显示发布时间<input v-model="publishDate" type="datetime-local"><small>留空时使用首次发布时间；不会定时发布。</small></label><label>内容许可<input v-model="content.license" maxlength="200"></label><label class="checkbox-label"><input v-model="content.commentEnabled" type="checkbox">允许留言</label></div></details>
  </fieldset>
  <details v-if="record" class="settings-section"><summary>修订记录与发布版本</summary><p class="muted">选择一个已保存版本用于发布，或把历史内容载入编辑器后继续修改。</p><div class="revision-list"><div v-for="revision in revisions" :key="revision.revision" class="revision-row"><label class="checkbox-label"><input v-model.number="chosenRevision" type="radio" name="revision" :value="revision.revision">版本 {{revision.revision}} · {{dateText(revision.createdAt)}} <span v-if="record.publishedRevision===revision.revision">（上次选定）</span></label><div class="actions"><button @click="historical=historical===revision.content?null:revision.content">查看正文</button><button @click="restore(revision)" :disabled="busy">载入编辑</button></div></div></div><Preview v-if="historical" :body="historical.body" :format="historical.format" :title="historical.title"/><details><summary>内容标识</summary><code>{{record.id}}</code></details></details>
  <div v-if="record?.publishedRevision!==null&&record&&!record.withdrawn" class="withdraw-area"><button class="danger-text" @click="withdraw" :disabled="busy">撤回公开内容</button></div>
  </template>
</template>
