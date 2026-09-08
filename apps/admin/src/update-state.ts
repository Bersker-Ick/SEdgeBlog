// Updates accept x.y.z and x.y.z-rc.N; unknown legacy values are not ordered.
export function compareUpdateVersions(
  left: string,
  right: string,
): number | null {
  const pattern = /^(\d+)\.(\d+)\.(\d+)(?:-rc\.(\d+))?$/;
  const a = pattern.exec(left),
    b = pattern.exec(right);
  if (!a || !b) return null;
  for (let i = 1; i <= 3; i++) {
    const x = BigInt(a[i]),
      y = BigInt(b[i]);
    if (x !== y) return x > y ? 1 : -1;
  }
  if (a[4] === undefined) return b[4] === undefined ? 0 : 1;
  if (b[4] === undefined) return -1;
  const x = BigInt(a[4]),
    y = BigInt(b[4]);
  return x === y ? 0 : x > y ? 1 : -1;
}

export function updatePhase(phase: string) {
  return (
    (
      {
        prepared: '下载完成',
        validating: '正在检查',
        switching: '正在切换版本',
        rolling_back: '正在恢复旧版本',
        rolled_back: '已恢复旧版本',
        awaiting_approval: '等待开始安装',
        queued: '等待开始',
        checking: '正在检查更新',
        planned: '等待下载',
        downloading: '正在下载',
        verifying: '正在校验',
        downloaded: '下载完成',
        ready: '可以安装',
        authorizing: '正在确认安装条件',
        draining: '等待当前任务完成',
        checkpointing: '正在准备备份',
        migrating: '正在安装',
        starting: '正在启动',
        healthchecking: '正在检查',
        committing: '正在完成安装',
        committed: '安装已提交，正在检查',
        succeeded: '已完成',
        completed: '已完成',
        failed: '未完成',
        cancelled: '已取消',
        recovering: '正在恢复',
        recovered: '已恢复旧版本',
        recovery_required: '需要恢复处理',
        'recovery-required': '需要恢复处理',
      } as Record<string, string>
    )[phase] || '正在处理'
  );
}
export function updateTerminal(phase: string) {
  return [
    'succeeded',
    'completed',
    'failed',
    'cancelled',
    'recovered',
    'recovery_required',
    'recovery-required',
    'downloaded',
    'prepared',
    'rolled_back',
    'ready',
  ].includes(phase);
}
