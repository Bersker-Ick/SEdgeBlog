export const SHARE_CHANNELS = [
  'qq',
  'qzone',
  'weibo',
  'wechat',
  'link',
] as const;

export type ShareChannel = (typeof SHARE_CHANNELS)[number];

export const SHARE_LABELS: Record<ShareChannel, string> = {
  qq: 'QQ',
  qzone: 'QQ空间',
  weibo: '微博',
  wechat: '微信',
  link: '复制链接',
};

export function normalizeShareChannels(value: unknown): ShareChannel[] {
  if (!Array.isArray(value)) return [...SHARE_CHANNELS];
  const picked = value.filter((channel): channel is ShareChannel =>
    SHARE_CHANNELS.includes(channel as ShareChannel),
  );
  return [...new Set(picked)];
}

/**
 * 分享目标只接受固定模板，全部参数重新编码；`wechat` 与 `link` 没有跳转地址。
 */
export function shareHref(
  channel: ShareChannel,
  url: string,
  title: string,
): string | null {
  const target = encodeURIComponent(url);
  const text = encodeURIComponent(title);
  switch (channel) {
    case 'qq':
      return `https://connect.qq.com/widget/shareqq/index.html?url=${target}&title=${text}`;
    case 'qzone':
      return `https://sns.qzone.qq.com/cgi-bin/qzshare/cgi_qzshare_onekey?url=${target}&title=${text}`;
    case 'weibo':
      return `https://service.weibo.com/share/share.php?url=${target}&title=${text}`;
    default:
      return null;
  }
}
