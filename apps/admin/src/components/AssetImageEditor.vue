<script setup lang="ts">
import { ref, computed, watch, onMounted } from 'vue';
import type {
  AssetItem,
  ImageRecipe,
} from '../../../../packages/contracts/src/assets';
import { ImageRecipeSchema } from '../../../../packages/contracts/src/assets';
import { send } from '../api';
import ErrorMessage from './ErrorMessage.vue';
const props = defineProps<{ asset: AssetItem; avif?: boolean }>();
const emit = defineEmits<{ saved: [jobId: string]; close: [] }>();
const recipe = ref<ImageRecipe>(ImageRecipeSchema.parse({})),
  canvas = ref<HTMLCanvasElement | null>(null),
  error = ref<unknown>(null),
  busy = ref(false),
  loaded = ref(false);
let picture: HTMLImageElement | undefined,
  drag: { x: number; y: number } | null = null;
const original = computed(() =>
  [...props.asset.versions]
    .reverse()
    .find(
      (v) => v.state === 'ready' && v.recipe.rotation === 0 && !v.recipe.crop,
    )
    ?.variants.find((v) => v.role === 'original'),
);
const width = computed(() =>
    recipe.value.rotation % 180
      ? original.value?.height || 0
      : original.value?.width || 0,
  ),
  height = computed(() =>
    recipe.value.rotation % 180
      ? original.value?.width || 0
      : original.value?.height || 0,
  );
const crop = computed(
  () =>
    recipe.value.crop || {
      left: 0,
      top: 0,
      width: width.value,
      height: height.value,
    },
);
function draw() {
  const el = canvas.value,
    ctx = el?.getContext('2d');
  if (!el || !ctx || !picture || !loaded.value || !width.value || !height.value)
    return;
  const scale = Math.min(1, 1000 / width.value, 650 / height.value);
  el.width = Math.round(width.value * scale);
  el.height = Math.round(height.value * scale);
  ctx.clearRect(0, 0, el.width, el.height);
  ctx.save();
  ctx.scale(el.width / width.value, el.height / height.value);
  ctx.translate(width.value / 2, height.value / 2);
  ctx.rotate((recipe.value.rotation * Math.PI) / 180);
  ctx.drawImage(
    picture,
    -(original.value?.width || 0) / 2,
    -(original.value?.height || 0) / 2,
    original.value?.width || 0,
    original.value?.height || 0,
  );
  ctx.restore();
  const c = crop.value,
    sx = el.width / width.value,
    sy = el.height / height.value;
  ctx.fillStyle = 'rgba(0,0,0,.48)';
  ctx.beginPath();
  ctx.rect(0, 0, el.width, el.height);
  ctx.rect(c.left * sx, c.top * sy, c.width * sx, c.height * sy);
  ctx.fill('evenodd');
  ctx.strokeStyle = '#fff';
  ctx.lineWidth = 2;
  ctx.strokeRect(
    c.left * sx + 1,
    c.top * sy + 1,
    Math.max(0, c.width * sx - 2),
    Math.max(0, c.height * sy - 2),
  );
}
function rotate() {
  recipe.value.rotation = ((recipe.value.rotation + 90) %
    360) as ImageRecipe['rotation'];
  recipe.value.crop = null;
}
function setCrop(key: keyof typeof crop.value, event: Event) {
  const v = Math.round(Number((event.target as HTMLInputElement).value));
  if (!Number.isFinite(v)) return;
  const c = { ...crop.value, [key]: v };
  c.left = Math.max(0, Math.min(c.left, width.value - 1));
  c.top = Math.max(0, Math.min(c.top, height.value - 1));
  c.width = Math.max(1, Math.min(c.width, width.value - c.left));
  c.height = Math.max(1, Math.min(c.height, height.value - c.top));
  recipe.value.crop = c;
}
function position(event: PointerEvent) {
  const rect = canvas.value!.getBoundingClientRect();
  return {
    x: Math.max(
      0,
      Math.min(
        width.value,
        Math.round(((event.clientX - rect.left) / rect.width) * width.value),
      ),
    ),
    y: Math.max(
      0,
      Math.min(
        height.value,
        Math.round(((event.clientY - rect.top) / rect.height) * height.value),
      ),
    ),
  };
}
function start(event: PointerEvent) {
  if (!loaded.value) return;
  drag = position(event);
  canvas.value?.setPointerCapture(event.pointerId);
}
function move(event: PointerEvent) {
  if (!drag) return;
  const end = position(event),
    left = Math.min(drag.x, end.x),
    top = Math.min(drag.y, end.y),
    w = Math.abs(end.x - drag.x),
    h = Math.abs(end.y - drag.y);
  if (w && h) recipe.value.crop = { left, top, width: w, height: h };
}
function finish() {
  drag = null;
}
function square() {
  const side = Math.min(width.value, height.value);
  recipe.value.crop = {
    left: Math.floor((width.value - side) / 2),
    top: Math.floor((height.value - side) / 2),
    width: side,
    height: side,
  };
}
async function save() {
  busy.value = true;
  error.value = null;
  try {
    const result = await send<{ jobId: string }>(
      `/admin/assets/${props.asset.id}/versions`,
      'POST',
      {
        operationId: crypto.randomUUID(),
        recipe: ImageRecipeSchema.parse(recipe.value),
      },
    );
    emit('saved', result.jobId);
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(() => {
  if (!original.value?.url) {
    error.value = new Error('原始尺寸的预览尚未就绪，请等待上传处理完成。');
    return;
  }
  picture = new Image();
  picture.onload = () => {
    loaded.value = true;
    draw();
  };
  picture.onerror = () => {
    error.value = new Error('图片预览暂时无法加载，请检查网络后重试。');
  };
  picture.src = original.value.url;
});
watch(recipe, draw, { deep: true, flush: 'post' });
</script>
<template>
  <section class="image-editor" aria-label="编辑图片">
    <header>
      <h3>裁剪与旋转</h3>
      <button :disabled="busy" @click="emit('close')">关闭编辑</button>
    </header>
    <ErrorMessage :error="error" />
    <p class="muted">
      在图片上拖动选取区域，或输入下方尺寸。保存会生成新版本，已插入文章的图片保持原样。
    </p>
    <div class="canvas-wrap">
      <canvas
        ref="canvas"
        aria-label="图片裁剪预览；可使用下方数值框调整选区"
        @pointerdown="start"
        @pointermove="move"
        @pointerup="finish"
        @pointercancel="finish"
      />
    </div>
    <div class="actions">
      <button :disabled="busy || !loaded" @click="rotate">顺时针旋转 90°</button
      ><button :disabled="busy || !loaded" @click="square">居中正方形</button
      ><button :disabled="busy || !loaded" @click="recipe.crop = null">
        取消裁剪
      </button>
    </div>
    <fieldset :disabled="busy || !loaded">
      <legend>裁剪区域（像素）</legend>
      <div class="fields">
        <label
          >左边距<input
            type="number"
            :value="crop.left"
            min="0"
            :max="width - 1"
            @change="setCrop('left', $event)" /></label
        ><label
          >上边距<input
            type="number"
            :value="crop.top"
            min="0"
            :max="height - 1"
            @change="setCrop('top', $event)" /></label
        ><label
          >宽度<input
            type="number"
            :value="crop.width"
            min="1"
            :max="width - crop.left"
            @change="setCrop('width', $event)" /></label
        ><label
          >高度<input
            type="number"
            :value="crop.height"
            min="1"
            :max="height - crop.top"
            @change="setCrop('height', $event)" /></label
        ><label
          >画质<input
            v-model.number="recipe.quality"
            type="number"
            min="40"
            max="100" /></label
        ><label
          >响应图片格式<select v-model="recipe.format">
            <option value="webp">WebP</option>
            <option v-if="avif" value="avif">AVIF</option>
          </select></label
        >
      </div>
    </fieldset>
    <button class="primary" :disabled="busy || !loaded" @click="save">
      {{ busy ? '正在保存…' : '保存为新版本' }}
    </button>
  </section>
</template>
<style scoped>
.image-editor {
  border-top: 1px solid var(--line);
  padding-top: 1rem;
}
.image-editor header,
.actions {
  display: flex;
  gap: 0.6rem;
  justify-content: space-between;
  align-items: center;
  flex-wrap: wrap;
}
.canvas-wrap {
  background: var(--bg);
  padding: 0.5rem;
  text-align: center;
  margin: 1rem 0;
}
canvas {
  max-width: 100%;
  height: auto;
  max-height: 65vh;
  touch-action: none;
  cursor: crosshair;
}
.actions {
  justify-content: flex-start;
}
.fields {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 0.7rem;
}
.fields label {
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
}
fieldset {
  border: 1px solid var(--line);
  margin: 1rem 0;
  padding: 0.8rem;
}
.muted {
  color: var(--muted);
  line-height: 1.6;
  font-size: 0.875rem;
}
h3 {
  margin: 0;
}
button {
  min-height: 44px;
}
@media (max-width: 600px) {
  .fields {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
