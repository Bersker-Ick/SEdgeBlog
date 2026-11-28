<script setup lang="ts">
import { computed } from 'vue';
import { dateText, session } from '../api';
import ReleaseCapacity from './ReleaseCapacity.vue';
import ReleaseSearchPush from './ReleaseSearchPush.vue';
import {
  deploymentLabels,
  releaseStatus,
  targetName,
  cleanupLabel,
  type ReleaseItem,
} from '../release-status';

const props = defineProps<{
  item: ReleaseItem;
  themeNames: Record<string, string>;
  canOverride: boolean;
  busy: boolean;
  capacity?: { blocked: boolean; pending: boolean };
}>();
const emit = defineEmits<{
  (event: 'retry', item: ReleaseItem): void;
  (event: 'rollback', item: ReleaseItem): void;
  (event: 'changed'): void;
  (event: 'capacity', value: { blocked: boolean; pending: boolean }): void;
}>();
const refreshKey = computed(
  () => props.item.state + props.item.deployments.map((d) => d.state).join(','),
);
</script>
<template>
  <div class="release-header">
    <div>
      <strong>第 {{ item.generation }} 次发布</strong
      ><time>{{ dateText(item.createdAt) }}</time>
    </div>
    <span class="status">{{ releaseStatus(item) }}</span>
  </div>
  <p v-if="item.theme" class="muted">
    外观：{{ themeNames[item.theme.packageDigest] || '历史主题' }}
    {{ item.theme.version }}
  </p>
  <p v-if="item.builtBy" class="muted">
    本次由{{
      item.builtBy.type === 'builder'
        ? `本机构建器「${item.builtBy.name || item.builtBy.deviceId || '设备'}」（${item.builtBy.platform || 'Windows'}）`
        : '服务器执行器'
    }}构建
  </p>
  <p v-if="item.revoked" class="muted">
    此版本含已申请撤回的内容，不能用作恢复版本。
  </p>
  <p
    v-if="item.cleanup?.some((task) => task.state !== 'deleted')"
    class="notice"
  >
    历史副本尚未清理。请查看详情中的目标和处理状态。
  </p>
  <p v-if="item.state === 'built' && !item.deployments.length" class="notice">
    若要更新站点，请先配置发布目标，再从文章或设置发起发布。
  </p>
  <ul v-if="item.deployments.length" class="deployment-list">
    <li v-for="deployment in item.deployments" :key="deployment.id">
      <strong>{{ targetName(deployment.target) }}</strong
      ><span>{{ deploymentLabels[deployment.state] }}</span
      ><a
        v-if="deployment.url && deployment.state === 'succeeded'"
        :href="deployment.url"
        target="_blank"
        rel="noopener noreferrer"
        >查看站点 ↗</a
      >
    </li>
  </ul>
  <p v-if="item.deployments.some((d) => d.state === 'unknown')" class="notice">
    发布结果仍在核对，请稍后刷新。若持续没有更新，可展开详情检查对应平台的发布记录。
  </p>
  <ReleaseCapacity
    v-if="item.state === 'built' || item.state === 'failed'"
    :release-id="item.id"
    :refresh-key="refreshKey"
    :can-publish="session?.role !== 'author'"
    @changed="emit('changed')"
    @state="emit('capacity', $event)"
  />
  <div v-if="canOverride" class="actions">
    <button
      v-if="
        !(capacity?.blocked || capacity?.pending) &&
        (item.state === 'failed' ||
          item.deployments.some((d) => ['failed', 'blocked'].includes(d.state)))
      "
      @click="emit('retry', item)"
      :disabled="busy"
    >
      重试发布</button
    ><button
      v-if="item.state === 'built' && !item.revoked"
      @click="emit('rollback', item)"
      :disabled="busy"
    >
      恢复文章版本
    </button>
  </div>
  <p
    v-if="
      !canOverride &&
      (item.state === 'failed' ||
        item.deployments.some((d) => ['failed', 'blocked'].includes(d.state)))
    "
    class="notice"
  >
    请联系站点所有者或管理员处理此发布任务。
  </p>
  <details class="release-details">
    <summary>发布详情</summary>
    <p>
      发布标识：<code>{{ item.id }}</code>
    </p>
    <template v-if="item.theme"
      ><p>
        主题标识：<code>{{ item.theme.id }}</code>
      </p>
      <p>
        主题包摘要：<code>{{ item.theme.packageDigest }}</code>
      </p>
      <p>外观配置版本：{{ item.theme.configRevision }}</p></template
    >
    <pre v-if="item.error">{{ item.error }}</pre>
    <div v-for="deployment in item.deployments" :key="deployment.id">
      <p>
        {{ deployment.target }} · <code>{{ deployment.id }}</code>
      </p>
      <pre v-if="deployment.error">{{ deployment.error }}</pre>
    </div>
    <div v-for="task in item.cleanup" :key="task.id">
      <p>
        {{ targetName(task.target) }} · 历史副本：{{ cleanupLabel(task.state) }}
      </p>
      <pre v-if="task.error">{{ task.error }}</pre>
    </div>
    <ReleaseSearchPush :release-id="item.id" />
  </details>
</template>
