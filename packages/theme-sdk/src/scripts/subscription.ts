import { analyticsAttribution, trackAnalytics } from './analytics';
import { registerPageMount } from './lifecycle';
type Pending = { operationId: string; email: string; honeypot: string; attribution?: ReturnType<typeof analyticsAttribution> };
registerPageMount((signal) => {
  for (const root of document.querySelectorAll<HTMLElement>(
    '[data-subscription]',
  )) {
    if (root.dataset.readOnly === 'true' || !root.dataset.api) continue;
    const api = root.dataset.api.replace(/\/$/, ''),
      key = `sedge-subscription:${api}`;
    const form = root.querySelector<HTMLFormElement>('form')!,
      email = form.elements.namedItem('email') as HTMLInputElement,
      button = form.querySelector<HTMLButtonElement>('button')!,
      status = root.querySelector<HTMLElement>('[data-subscription-status]')!;
    let pending: Pending | null = null,
      busy = false;
    try {
      const saved = sessionStorage.getItem(key);
      if (saved) {
        const value = JSON.parse(saved);
        if (
          typeof value.email === 'string' &&
          typeof value.operationId === 'string' &&
          typeof value.honeypot === 'string'
        )
          pending = value;
      }
      sessionStorage.setItem(`${key}:storage-check`, '1');
      sessionStorage.removeItem(`${key}:storage-check`);
    } catch {
      status.textContent =
        '浏览器未允许保存提交记录，请允许本页使用存储后重试。';
      continue;
    }
    email.disabled = false;
    button.disabled = false;
    if (pending) {
      email.value = pending.email;
      email.readOnly = true;
      button.textContent = '重试这次订阅';
      status.textContent = '上次订阅结果尚待确认，请重试同一请求。';
    }
    form.addEventListener(
      'submit',
      async (event) => {
        event.preventDefault();
        if (busy) return;
        if (!pending) {
          pending = {
            attribution: analyticsAttribution(),
            email: email.value.trim(),
            operationId: crypto.randomUUID(),
            honeypot: (form.elements.namedItem('honeypot') as HTMLInputElement)
              .value,
          };
        }
        try {
          sessionStorage.setItem(key, JSON.stringify(pending));
        } catch {
          status.textContent = '无法保存提交记录，尚未发送。请允许存储后重试。';
          return;
        }
        trackAnalytics('subscription_submit');
        busy = true;
        button.disabled = true;
        email.readOnly = true;
        status.textContent = '正在提交…';
        try {
          const response = await fetch(`${api}/api/public/subscriptions`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(pending),
            signal: AbortSignal.timeout(15000),
          });
          if (!response.ok) {
            // A definite validation rejection is safe to edit; other outcomes retain the exact operation.
            if (response.status === 400) {
              pending = null;
              sessionStorage.removeItem(key);
              email.readOnly = false;
              status.textContent = '请检查邮箱地址后重新提交。';
              button.textContent = '订阅更新';
              return;
            }
            throw Error('subscription');
          }
          await response.json();
          sessionStorage.removeItem(key);
          pending = null;
          email.value = '';
          email.readOnly = false;
          button.textContent = '订阅更新';
          status.textContent =
            '请求已收到。如需确认，请查看邮箱并点击确认链接。';
        } catch {
          status.textContent =
            '暂时无法确认结果。请重试这次订阅，或稍后查看邮箱。';
          button.textContent = '重试这次订阅';
        } finally {
          busy = false;
          if (!signal.aborted) button.disabled = false;
        }
      },
      { signal },
    );
  }
});
