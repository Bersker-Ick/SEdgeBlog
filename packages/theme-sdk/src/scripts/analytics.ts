import type {
  PublicAnalytics,
  AnalyticsEvent,
} from '../../../contracts/src/analytics';
let navigationId = '';
function configuration(): PublicAnalytics | null {
  try {
    const data = document.querySelector<HTMLElement>('[data-sedge-analytics]')
      ?.dataset.sedgeAnalytics;
    if (!data || document.documentElement.dataset.sedgePreview !== 'false')
      return null;
    const config = JSON.parse(data) as PublicAnalytics;
    if (
      !config.enabled ||
      !config.allowedOrigins.includes(location.origin) ||
      (config.respectPrivacy &&
        (navigator.doNotTrack === '1' ||
          (navigator as Navigator & { globalPrivacyControl?: boolean })
            .globalPrivacyControl))
    )
      return null;
    return config;
  } catch {
    return null;
  }
}
function ids(config: PublicAnalytics) {
  try {
    const timestamp = Date.now(),
      key = `sedge-analytics:${config.siteId}`,
      old = JSON.parse(sessionStorage.getItem(key) || 'null');
    const current =
      old && timestamp - old.at < 1800000 ? old : { id: crypto.randomUUID() };
    sessionStorage.setItem(key, JSON.stringify({ ...current, at: timestamp }));
    let visitorToken: string | undefined;
    if (config.estimateVisitors) {
      const stored = JSON.parse(
          localStorage.getItem(`${key}:visitor`) || 'null',
        ),
        visitor =
          stored && timestamp - stored.at < 86400000
            ? stored
            : { id: crypto.randomUUID(), at: timestamp };
      localStorage.setItem(`${key}:visitor`, JSON.stringify(visitor));
      visitorToken = visitor.id;
    } else localStorage.removeItem(`${key}:visitor`);
    return { sessionId: current.id as string, visitorToken };
  } catch {
    return {};
  }
}
function referrer() {
  try {
    return document.referrer ? new URL(document.referrer).hostname : undefined;
  } catch {
    return undefined;
  }
}
export function analyticsAttribution() {
  const config = configuration();
  return config
    ? {
        siteId: config.siteId,
        epoch: config.epoch,
        pagePath: location.pathname,
        contentId:
          document.querySelector<HTMLElement>('[data-analytics-content]')
            ?.dataset.analyticsContent || undefined,
        referrerHost: referrer(),
      }
    : undefined;
}
export function trackAnalytics(
  eventType: AnalyticsEvent['eventType'],
  properties: Record<string, unknown> = {},
) {
  const config = configuration();
  if (!config) return;
  const attribution = analyticsAttribution();
  const payload = {
    siteId: config.siteId,
    epoch: config.epoch,
    events: [
      {
        schemaVersion: 1,
        eventId: crypto.randomUUID(),
        eventType,
        pagePath: location.pathname,
        contentId: attribution?.contentId,
        releaseId: document.documentElement.dataset.sedgeRelease,
        occurredAt: new Date().toISOString(),
        ...ids(config),
        referrerHost: referrer(),
        properties,
      },
    ],
  };
  try {
    void fetch(config.endpoint, {
      method: 'POST',
      credentials: 'omit',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      keepalive: true,
      signal: AbortSignal.timeout(1500),
    }).catch(() => {});
  } catch {
    /* Analytics never interrupts reading. */
  }
}
function pageview(event: Event) {
  const id = (event as CustomEvent<{ navigationId: string }>).detail
    ?.navigationId;
  if (!id || navigationId === id) return;
  navigationId = id;
  trackAnalytics('pageview');
  if (document.querySelector('[data-subscription]'))
    trackAnalytics('subscription_view');
}
document.addEventListener('sedge:pageview', pageview);
document.addEventListener('sedge:search', (event) => {
  const d = (event as CustomEvent).detail,
    config = configuration();
  if (!config) return;
  trackAnalytics('search', {
    resultCount: d.resultCount,
    duration: d.duration,
    ...(config.recordSearchTerms ? { term: String(d.term).slice(0, 80) } : {}),
  });
});
// This module runs once; additional mount callbacks cannot duplicate the initial event.
queueMicrotask(() =>
  document.dispatchEvent(
    new CustomEvent('sedge:pageview', {
      detail: { navigationId: crypto.randomUUID() },
    }),
  ),
);
