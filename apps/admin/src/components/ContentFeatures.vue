<script setup lang="ts">
import { onMounted, ref } from 'vue';
import type {
  ContentFeatures,
  ContentInput,
  SiteSettings,
  AdminContent,
} from '../../../../packages/contracts/src/index';
import { api } from '../api';
import MediaPicker, { type MediaItem } from './MediaPicker.vue';
import ErrorMessage from './ErrorMessage.vue';
const props = defineProps<{ kind: ContentInput['kind']; disabled?: boolean }>();
const emit = defineEmits<{ template: [value: ContentFeatures['template']] }>();
const features = defineModel<ContentFeatures>({ required: true });
const settings = ref<SiteSettings | null>(null),
  error = ref<unknown>(null),
  showMedia = ref(false),
  mediaTarget = ref<'photo' | 'logo'>('photo');
const groups = ref<string[]>([]);
async function load() {
  try {
    const result = await Promise.all([
      api<SiteSettings>('/admin/writing/settings'),
      props.kind === 'link'
        ? api<AdminContent[]>('/admin/contents?kind=link')
        : Promise.resolve([]),
    ]);
    settings.value = result[0];
    groups.value = [
      ...new Set(
        result[1].map((item) => item.content.features?.link?.group || '朋友'),
      ),
    ];
    error.value = null;
  } catch (e) {
    error.value = e;
  }
}
function pick(item: MediaItem) {
  if (mediaTarget.value === 'logo' && features.value.link)
    features.value.link.logo = item.url;
  else if (features.value.photos.length < 300)
    features.value.photos.push({ url: item.url, alt: item.name, caption: '' });
}
function move(index: number, offset: number) {
  const photos = features.value.photos,
    target = index + offset;
  if (target >= 0 && target < photos.length)
    [photos[index], photos[target]] = [photos[target]!, photos[index]!];
}
onMounted(load);
</script>
<template>
  <section v-if="kind === 'link' && features.link" class="form-section">
    <h2>友链信息</h2>
    <div class="form-grid">
      <label class="full-width"
        >网站地址<input
          v-model="features.link.url"
          type="url"
          placeholder="https://"
          required
      /></label>
      <label
        >分组<input
          v-model="features.link.group"
          maxlength="80"
          list="friend-groups"
          placeholder="朋友"
      /></label>
      <label
        >网站图标<input
          v-model="features.link.logo"
          type="url"
          placeholder="https://"
      /></label>
    </div>
    <datalist id="friend-groups">
      <option v-for="name in groups" :key="name" :value="name" />
    </datalist>
    <button
      type="button"
      @click="
        mediaTarget = 'logo';
        showMedia = !showMedia;
      "
    >
      {{ showMedia ? '收起图片' : '选择网站图标' }}
    </button>
    <MediaPicker v-if="showMedia" selectable @select="pick" />
  </section>
  <section v-if="kind === 'album'" class="form-section">
    <div class="ordered-heading">
      <h2>相册图片</h2>
      <span class="muted">{{ features.photos.length }} / 300 张</span>
    </div>
    <p v-if="!features.photos.length" class="muted">
      先添加图片，再按阅读顺序编排。
    </p>
    <ol class="photo-order-list">
      <li
        v-for="(photo, index) in features.photos"
        :key="index"
        class="photo-order-row"
      >
        <img
          v-if="photo.url"
          :src="photo.url"
          :alt="photo.alt || '相册图片'"
          loading="lazy"
          referrerpolicy="no-referrer"
        />
        <div class="form-grid">
          <label class="full-width"
            >图片地址<input v-model="photo.url" type="url" required /></label
          ><label
            >替代文字<input
              v-model="photo.alt"
              maxlength="300"
              placeholder="描述画面，供无法看到图片的读者阅读" /></label
          ><label
            >图片说明<input v-model="photo.caption" maxlength="500"
          /></label>
        </div>
        <div class="actions">
          <button
            type="button"
            :disabled="index === 0"
            :aria-label="`上移第 ${index + 1} 张图片`"
            @click="move(index, -1)"
          >
            上移</button
          ><button
            type="button"
            :disabled="index === features.photos.length - 1"
            :aria-label="`下移第 ${index + 1} 张图片`"
            @click="move(index, 1)"
          >
            下移</button
          ><button
            type="button"
            :aria-label="`移除第 ${index + 1} 张图片`"
            @click="features.photos.splice(index, 1)"
          >
            移除
          </button>
        </div>
      </li>
    </ol>
    <div class="actions">
      <button
        type="button"
        :disabled="features.photos.length >= 300"
        @click="
          mediaTarget = 'photo';
          showMedia = !showMedia;
        "
      >
        {{ showMedia ? '收起媒体' : '从媒体添加图片' }}</button
      ><button
        type="button"
        :disabled="features.photos.length >= 300"
        @click="features.photos.push({ url: '', alt: '', caption: '' })"
      >
        添加外部图片
      </button>
    </div>
    <MediaPicker v-if="showMedia" selectable @select="pick" />
  </section>
  <details class="settings-section">
    <summary>
      {{ kind === 'page' ? '页面模板与显示' : '作者、语言与显示' }}
    </summary>
    <ErrorMessage :error="error" /><button
      v-if="error"
      type="button"
      @click="load"
    >
      重新读取作者
    </button>
    <div class="form-grid">
      <label
        >作者<select v-model="features.authorId">
          <option value="">站点默认作者</option>
          <option
            v-if="
              features.authorId &&
              !settings?.authors?.some((x) => x.id === features.authorId)
            "
            :value="features.authorId"
          >
            原作者已不在作者列表
          </option>
          <option
            v-for="author in settings?.authors || []"
            :key="author.id"
            :value="author.id"
          >
            {{ author.name }}
          </option>
        </select></label
      >
      <label
        >内容语言<select v-model="features.locale">
          <option value="zh-CN">简体中文</option>
          <option value="en">English</option>
        </select></label
      >
      <label
        >同文翻译标记<input
          v-model="features.translationKey"
          maxlength="100"
          placeholder="例如 getting-started"
        /><small>不同语言的同一篇内容填写相同标记。</small></label
      >
      <label v-if="kind === 'page'"
        >页面用途<select
          v-model="features.template"
          @change="emit('template', features.template)"
        >
          <option value="default">普通页面</option>
          <option value="guestbook">留言板</option>
          <option value="links">友链集合</option>
          <option value="moments">瞬间集合</option>
          <option value="photos">相册集合</option>
          <option value="feeds">订阅动态</option>
          <option value="safe-link">外链访问提示</option>
        </select></label
      >
      <label v-if="kind === 'post'"
        >列表封面<select v-model="features.thumbnail">
          <option value="default">跟随主题</option>
          <option value="left">左侧封面</option>
          <option value="right">右侧封面</option>
          <option value="background">背景封面</option>
          <option value="none">不显示封面</option>
        </select></label
      >
      <label class="checkbox-label"
        ><input v-model="features.pinned" type="checkbox" />置顶显示</label
      ><label class="checkbox-label"
        ><input v-model="features.share" type="checkbox" />显示分享入口</label
      ><label class="checkbox-label"
        ><input v-model="features.donate" type="checkbox" />显示赞赏入口</label
      >
      <label class="full-width"
        >阅读提示<textarea
          v-model="features.notice"
          maxlength="500"
          rows="2"
          placeholder="需要读者提前了解的说明，可留空"
        />
      </label>
      <label
        >转载来源名称<input
          v-model="features.sourceName"
          maxlength="200" /></label
      ><label
        >原文地址<input
          v-model="features.sourceUrl"
          type="url"
          placeholder="https://"
      /></label>
      <label v-if="kind === 'post' || kind === 'page'" class="full-width"
        >阅读摘要<textarea
          v-model="features.summary"
          rows="4"
          maxlength="2000"
        /><small
          >可手动填写或生成后继续编辑，与正文一起保存为草稿。</small
        ></label
      >
    </div>
  </details>
</template>
