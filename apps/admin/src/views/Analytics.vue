<script setup lang="ts">
import { ref, computed, onMounted } from 'vue';
import { api, send, session } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import type { AnalyticsSettings } from '@sedge/contracts';
type Overview = {
  settings: AnalyticsSettings & {
    startedAt: string | null;
    rawAvailableFrom: string | null;
  };
  range: { from: string; to: string };
  trend: { day: string; eventType: string; count: number }[];
  previous: { eventType: string; count: number }[];
  dailyAudience: { day: string; kind: string; count: number }[];
  collectedDays: { day: string }[];
};
const from = ref(
    new Date(Date.now() - 29 * 86400000).toISOString().slice(0, 10),
  ),
  to = ref(new Date().toISOString().slice(0, 10)),
  overview = ref<Overview | null>(null),
  contents = ref<{ contentId: string; path: string; views: number }[]>([]),
  sources = ref<{ source: string; views: number }[]>([]),
  search = ref<{
    terms: { term: string; count: number }[];
    buckets: { duration: string; resultsBucket: string; count: number }[];
  } | null>(null),
  conversions = ref<{
    accepted: number;
    confirmedForCohort: number;
    matureAccepted: number;
    matureConfirmed: number;
  } | null>(null),
  error = ref<unknown>(null),
  busy = ref(false),
  table = ref(false),
  showSettings = ref(false),
  draft = ref<AnalyticsSettings>({
    enabled: false,
    estimateVisitors: false,
    recordSearchTerms: false,
    respectPrivacy: true,
    dailyBudget: 100000,
  }),
  message = ref('');
const mayManage = computed(() =>
  ['owner', 'admin'].includes(session.value?.role || ''),
);
const pageviews = computed(
  () => overview.value?.trend.filter((r) => r.eventType === 'pageview') || [],
);
const total = computed(() => pageviews.value.reduce((n, r) => n + r.count, 0));
const previous = computed(
  () =>
    overview.value?.previous.find((r) => r.eventType === 'pageview')?.count ||
    0,
);
const difference = computed(() =>
  previous.value
    ? `${(((total.value - previous.value) / previous.value) * 100).toFixed(1)}%`
    : null,
);
const max = computed(() => Math.max(1, ...pageviews.value.map((r) => r.count)));
const dots = computed(() =>
  pageviews.value.map((r) => ({
    day: r.day,
    count: r.count,
    x:
      36 +
      ((Date.parse(r.day) - Date.parse(from.value)) /
        Math.max(86400000, Date.parse(to.value) - Date.parse(from.value))) *
        620,
    y: 190 - (r.count / max.value) * 160,
  })),
);
const paths = computed(() => {
  const groups: string[] = [];
  let group: string[] = [];
  let last = '';
  for (const d of dots.value) {
    if (last && Date.parse(d.day) - Date.parse(last) > 86400000) {
      groups.push(group.join(' '));
      group = [];
    }
    group.push(`${d.x},${d.y}`);
    last = d.day;
  }
  if (group.length) groups.push(group.join(' '));
  return groups;
});
const visitorAverage = computed(() => {
  const rows =
    overview.value?.dailyAudience.filter((r) => r.kind === 'visitor') || [];
  return rows.length
    ? (rows.reduce((n, r) => n + r.count, 0) / rows.length).toFixed(1)
    : null;
});
async function load() {
  busy.value = true;
  error.value = null;
  try {
    const q = `?from=${from.value}&to=${to.value}`;
    const result = await Promise.all([
      api<Overview>('/admin/analytics/overview' + q),
      api<typeof contents.value>('/admin/analytics/contents' + q),
      api<typeof sources.value>('/admin/analytics/sources' + q),
      api<typeof search.value>('/admin/analytics/search' + q),
      api<typeof conversions.value>('/admin/analytics/conversions' + q),
    ]);
    [
      overview.value,
      contents.value,
      sources.value,
      search.value,
      conversions.value,
    ] = result;
    const s = result[0].settings;
    draft.value = {
      enabled: s.enabled,
      estimateVisitors: s.estimateVisitors,
      recordSearchTerms: s.recordSearchTerms,
      respectPrivacy: s.respectPrivacy,
      dailyBudget: s.dailyBudget,
    };
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function saveSettings() {
  busy.value = true;
  error.value = null;
  try {
    await send('/admin/analytics/settings', 'PUT', draft.value);
    showSettings.value = false;
    message.value =
      '设置已保存。重新预览并发布站点后，读者页面会使用新的采集选项。';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
async function clearSearch() {
  busy.value = true;
  error.value = null;
  try {
    await send('/admin/analytics/settings', 'DELETE');
    message.value = '已删除搜索词记录。';
    await load();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
onMounted(load);
</script>
<template>
  <header class="page-header">
    <h1>访问统计</h1>
    <button v-if="mayManage" @click="showSettings = !showSettings">
      统计设置
    </button>
  </header>
  <ErrorMessage :error="error" />
  <p v-if="message" role="status">{{ message }}</p>
  <form
    v-if="showSettings"
    class="settings-section"
    @submit.prevent="saveSettings"
  >
    <label><input type="checkbox" v-model="draft.enabled" />启用访问统计</label
    ><label
      ><input
        type="checkbox"
        v-model="draft.estimateVisitors"
      />估算每日访客</label
    >
    <p class="muted">使用24小时有效的随机浏览器标识，不用于跨日识别。</p>
    <label
      ><input
        type="checkbox"
        v-model="draft.recordSearchTerms"
      />记录搜索词</label
    >
    <p class="muted">搜索词可能含私人信息。默认只统计搜索次数和结果数量。</p>
    <label
      ><input
        type="checkbox"
        v-model="draft.respectPrivacy"
      />尊重浏览器“不跟踪”和全局隐私设置</label
    ><label
      >每天最多接收事件<input
        v-model.number="draft.dailyBudget"
        type="number"
        min="100"
        max="1000000"
    /></label>
    <div class="actions">
      <button class="primary" :disabled="busy">保存设置</button
      ><button type="button" :disabled="busy" @click="clearSearch">
        删除搜索词记录
      </button>
    </div>
  </form>
  <div v-if="overview && !overview.settings.enabled" class="empty-state">
    <p>访问统计尚未启用。</p>
    <button v-if="mayManage" @click="showSettings = true">设置访问统计</button>
    <p v-else>请联系站点所有者开启统计。</p>
  </div>
  <template v-else-if="overview"
    ><form class="date-range" @submit.prevent="load">
      <label>开始日期<input type="date" v-model="from" required /></label
      ><label>结束日期<input type="date" v-model="to" required /></label
      ><button :disabled="busy">查看</button
      ><span class="muted">按 UTC 日期汇总</span>
    </form>
    <div v-if="!overview.collectedDays.length" class="empty-state">
      所选日期暂无采集数据。启用并发布后，读者访问会逐步显示在这里。
    </div>
    <template v-else
      ><section class="trend">
        <div class="trend-heading">
          <div>
            <h2>页面浏览</h2>
            <p class="big-number">
              {{ total.toLocaleString() }}
              <small v-if="difference">较上一等长周期 {{ difference }}</small>
            </p>
            <p
              v-if="overview.settings.estimateVisitors && visitorAverage"
              class="muted"
            >
              有访客记录日期的每日平均估算访客 {{ visitorAverage }}
            </p>
          </div>
          <button @click="table = !table">
            {{ table ? '显示趋势图' : '显示数据表' }}
          </button>
        </div>
        <svg
          v-if="!table && dots.length"
          viewBox="0 0 700 225"
          role="img"
          aria-label="每日页面浏览趋势；缺少采集数据的日期不连接"
        >
          <line
            x1="36"
            y1="190"
            x2="660"
            y2="190"
            stroke="currentColor"
            opacity=".25"
          />
          <text x="0" y="30" font-size="12">{{ max }}</text>
          <polyline
            v-for="(path, index) in paths"
            :key="index"
            :points="path"
            fill="none"
            stroke="var(--accent)"
            stroke-width="2"
          />
          <circle
            v-for="dot in dots"
            :key="dot.day"
            :cx="dot.x"
            :cy="dot.y"
            r="3"
            fill="var(--accent)"
          >
            <title>{{ dot.day }}：{{ dot.count }}</title>
          </circle>
          <text x="36" y="215" font-size="12">{{ from }}</text>
          <text x="575" y="215" font-size="12">{{ to }}</text>
        </svg>
        <table v-if="table">
          <thead>
            <tr>
              <th>日期（UTC）</th>
              <th>页面浏览</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="row in pageviews" :key="row.day">
              <td>{{ row.day }}</td>
              <td>{{ row.count }}</td>
            </tr>
          </tbody>
        </table>
      </section>
      <div class="analytics-tables">
        <section>
          <h2>热门页面</h2>
          <table>
            <thead>
              <tr>
                <th>页面</th>
                <th>浏览</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in contents" :key="row.path">
                <td>{{ row.path }}</td>
                <td>{{ row.views }}</td>
              </tr>
            </tbody>
          </table>
        </section>
        <section>
          <h2>访问来源</h2>
          <table>
            <thead>
              <tr>
                <th>来源</th>
                <th>浏览</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in sources" :key="row.source">
                <td>{{ row.source || '直接或未知' }}</td>
                <td>{{ row.views }}</td>
              </tr>
            </tbody>
          </table>
        </section>
      </div>
      <section v-if="session?.role !== 'author'" class="settings-section">
        <h2>搜索</h2>
        <p v-if="!search?.buckets.length" class="muted">暂无搜索记录。</p>
        <table v-else>
          <thead>
            <tr>
              <th>耗时</th>
              <th>结果数量</th>
              <th>次数</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="row in search.buckets"
              :key="row.duration + row.resultsBucket"
            >
              <td>
                {{
                  {
                    fast: '250毫秒以内',
                    medium: '250毫秒至1秒',
                    slow: '超过1秒',
                  }[row.duration]
                }}
              </td>
              <td>
                {{
                  { zero: '没有结果', few: '1–9条', many: '10条以上' }[
                    row.resultsBucket
                  ]
                }}
              </td>
              <td>{{ row.count }}</td>
            </tr>
          </tbody>
        </table>
        <table
          v-if="overview.settings.recordSearchTerms && search?.terms.length"
        >
          <thead>
            <tr>
              <th>搜索词</th>
              <th>次数</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(row, index) in search.terms" :key="index">
              <td>{{ row.term }}</td>
              <td>{{ row.count }}</td>
            </tr>
          </tbody>
        </table>
      </section>
      <section class="settings-section">
        <h2>邮件订阅</h2>
        <p v-if="!conversions?.accepted" class="muted">
          此期间暂无可归因的订阅申请。
        </p>
        <template v-else
          ><p>
            此期间受理 {{ conversions.accepted }} 次申请，其中
            {{ conversions.confirmedForCohort || 0 }} 次已确认。
          </p>
          <p v-if="conversions.matureAccepted">
            已满7天的 {{ conversions.matureAccepted }} 次申请，7天内确认率
            {{
              (
                ((conversions.matureConfirmed || 0) /
                  conversions.matureAccepted) *
                100
              ).toFixed(1)
            }}%。
          </p>
          <p v-else class="muted">
            申请尚未满7天，暂不计算7天确认率。
          </p></template
        >
      </section>
    </template></template
  >
</template>
<style scoped>
.date-range,
.actions,
.trend-heading {
  display: flex;
  align-items: end;
  gap: 16px;
  flex-wrap: wrap;
}
.date-range {
  margin: 24px 0;
}
.trend-heading {
  justify-content: space-between;
}
.big-number {
  font-size: 2.6rem;
  margin: 12px 0;
}
.big-number small {
  font-size: 0.9rem;
  color: var(--muted);
}
.trend svg {
  width: 100%;
  max-height: 280px;
  color: var(--muted);
}
.analytics-tables {
  display: grid;
  grid-template-columns: 2fr 1fr;
  gap: 28px;
  margin-top: 28px;
}
.analytics-tables td {
  overflow-wrap: anywhere;
}
.settings-section > label {
  display: block;
  margin-block: 16px;
}
.settings-section input[type='number'] {
  max-width: 200px;
}
.settings-section input[type='checkbox'] {
  width: auto;
  margin-right: 8px;
}
table {
  width: 100%;
  text-align: left;
}
th,
td {
  padding: 12px 6px;
  border-bottom: 1px solid var(--border);
}
@media (max-width: 760px) {
  .analytics-tables {
    grid-template-columns: 1fr;
  }
  .date-range label {
    flex: 1;
    min-width: 130px;
  }
}
</style>
