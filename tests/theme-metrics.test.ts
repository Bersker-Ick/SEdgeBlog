import test from 'node:test';
import assert from 'node:assert/strict';
import { heat, formatHeat, HEAT_BASE } from '../packages/theme-sdk/src/heat.ts';
import { normalizeMetrics } from '../packages/theme-sdk/src/metrics.ts';

// 2026-11-22 从现站首页（Halo + Dream2 Plus 1.22.7）抓取的 (访问, 评论, 赞, 热度)。
// 这组断言的意义是“与旧站数字逐位一致”，不是自证公式；改常量会立刻红。
const samples: [number, number, number, number][] = [
  [1296, 0, 11, 175.6],
  [704, 0, 9, 112.4],
  [1200, 1, 10, 167.0],
  [2495, 1, 6, 288.5],
  [481, 0, 4, 80.1],
  [521, 1, 4, 87.1],
  [178, 0, 2, 45.8],
  [309, 0, 4, 62.9],
  [225, 0, 1, 48.5],
  [931, 0, 0, 117.1],
];

test('热度与旧站首页样本逐位一致', () => {
  for (const [views, comments, likes, expected] of samples) {
    assert.equal(
      heat(views, likes, comments),
      expected,
      `${views}/${comments}/${likes} 应得 ${expected}`,
    );
  }
});

test('热度格式固定一位小数并带摄氏度', () => {
  assert.equal(formatHeat(931, 0, 0), '117.1℃');
  assert.equal(formatHeat(0, 0, 0), `${HEAT_BASE.toFixed(1)}℃`);
  assert.match(formatHeat(12345, 7, 2), /^\d+\.\d℃$/);
});

test('元信息配置过滤未知值并按配置顺序输出', () => {
  assert.deepEqual(normalizeMetrics(undefined), [
    'views',
    'comments',
    'likes',
    'heat',
  ]);
  assert.deepEqual(normalizeMetrics(['heat', 'views']), ['heat', 'views']);
  assert.deepEqual(normalizeMetrics(['views', 'views', 'bogus', 3]), ['views']);
  assert.deepEqual(normalizeMetrics([]), []);
});
