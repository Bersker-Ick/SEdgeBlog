import type {
  CommentInputSchema,
  PublicComment,
  OperationReceipt,
} from '../../../../packages/contracts/src/index';
import type { z } from 'zod';
type CommentInput = z.infer<typeof CommentInputSchema>;
type LikeRequest = { operationId: string; liked: boolean; sequence: number };
class RequestError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
  ) {
    super(message);
  }
}

for (const root of document.querySelectorAll<HTMLElement>(
  '[data-interactions]',
))
  void initialize(root);
async function initialize(root: HTMLElement) {
  const api = (root.dataset.api ?? '').replace(/\/$/, ''),
    subject = root.dataset.subject!;
  const connection = root.querySelector<HTMLElement>('[data-connection]')!,
    form = root.querySelector<HTMLFormElement>('[data-comment-form]');
  const like = root.querySelector<HTMLButtonElement>('[data-like]')!,
    likes = root.querySelector<HTMLElement>('[data-likes]')!,
    views = root.querySelector<HTMLElement>('[data-views]')!;
  const list = root.querySelector<HTMLOListElement>('[data-comment-list]')!,
    more = root.querySelector<HTMLButtonElement>('[data-more]')!;
  const status = root.querySelector<HTMLElement>('[data-submit-status]');
  const reconnect = root.querySelector<HTMLButtonElement>('[data-reconnect]')!;
  reconnect.addEventListener('click', () => location.reload());
  const prefix = `sedge:${api}:${subject}`,
    tokenKey = `sedge-visitor:${api}`;
  let token: string | null = null,
    visitorPromise: Promise<string> | null = null,
    pending: CommentInput | null = null,
    pendingLike: LikeRequest | null = null,
    liked = false,
    sequence = 0,
    cursor: string | null = null;
  let storageAvailable = true,
    busy = false;
  const read = (key: string) => {
    try {
      return localStorage.getItem(key);
    } catch {
      storageAvailable = false;
      return null;
    }
  };
  const write = (key: string, value: unknown) => {
    try {
      localStorage.setItem(key, JSON.stringify(value));
      return true;
    } catch {
      storageAvailable = false;
      return false;
    }
  };
  const remove = (key: string) => {
    try {
      localStorage.removeItem(key);
    } catch {}
  };
  const parse = <T>(value: string | null): T | null => {
    try {
      return value ? JSON.parse(value) : null;
    } catch {
      return null;
    }
  };
  token = read(tokenKey);
  let latestReceipt = parse<OperationReceipt>(read(`${prefix}:receipt`));
  const receiptMessage = (receipt: OperationReceipt) =>
    receipt.status === 'approved'
      ? '最近提交的留言已公开。'
      : receipt.status === 'hidden'
        ? '最近提交的留言未公开。'
        : '最近提交的留言正在等待审核。';
  async function request<T>(
    path: string,
    method = 'GET',
    body?: unknown,
    anonymous = false,
  ): Promise<T> {
    const visitor = anonymous ? null : await getVisitor();
    const response = await fetch(`${api}${path}`, {
      method,
      headers: {
        'Content-Type': 'application/json',
        ...(visitor ? { 'X-Visitor-Token': visitor } : {}),
      },
      ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
      signal: AbortSignal.timeout(15000),
    });
    const payload = await response.json();
    if (!response.ok)
      throw new RequestError(
        response.status,
        payload.error?.code || 'REQUEST_FAILED',
        payload.error?.message || '请求未能完成',
      );
    return payload.data as T;
  }
  async function getVisitor(): Promise<string> {
    if (token) return token;
    if (visitorPromise) return visitorPromise;
    visitorPromise = (async () => {
      const data = await request<{ token: string }>(
        '/api/public/visitor',
        'POST',
        {},
        true,
      );
      try {
        localStorage.setItem(tokenKey, data.token);
      } catch {
        storageAvailable = false;
        throw new Error('storage');
      }
      token = data.token;
      return data.token;
    })();
    try {
      return await visitorPromise;
    } finally {
      visitorPromise = null;
    }
  }
  const subjectPath = `/api/public/subjects/${encodeURIComponent(subject)}`;
  function setLocked(locked: boolean) {
    if (!form) return;
    for (const input of form.querySelectorAll<
      HTMLInputElement | HTMLTextAreaElement
    >('input:not([type=hidden]),textarea'))
      input.readOnly = locked;
    for (const reply of root.querySelectorAll<HTMLButtonElement>(
      '[data-reply],[data-cancel-reply]',
    ))
      reply.disabled = locked;
    form.querySelector<HTMLButtonElement>('[type=submit]')!.textContent = locked
      ? '核对并重试'
      : '提交留言';
  }
  function fill(draft: Partial<CommentInput>) {
    if (!form) return;
    for (const key of [
      'name',
      'email',
      'website',
      'body',
      'parentId',
    ] as const) {
      const input = form.elements.namedItem(key) as HTMLInputElement;
      input.value = draft[key] || '';
    }
  }
  function values(): Omit<CommentInput, 'operationId'> {
    const data = new FormData(form!);
    return {
      name: String(data.get('name') || '').trim(),
      email: String(data.get('email') || '').trim(),
      website: String(data.get('website') || '').trim(),
      body: String(data.get('body') || '').trim(),
      parentId: String(data.get('parentId') || '') || null,
      honeypot: String(data.get('honeypot') || ''),
    };
  }
  function replyTo(id: string, name: string) {
    if (!form || pending) return;
    (form.elements.namedItem('parentId') as HTMLInputElement).value = id;
    const label = form.querySelector<HTMLElement>('[data-reply-label]')!;
    label.hidden = false;
    label.querySelector('span')!.textContent = `回复 ${name}`;
    form.querySelector('textarea')!.focus();
    write(`${prefix}:draft`, values());
  }
  root.addEventListener('click', (event) => {
    const button = (event.target as HTMLElement).closest<HTMLButtonElement>(
      '[data-reply]',
    );
    if (button) replyTo(button.dataset.reply!, button.dataset.name!);
  });
  form?.querySelector('[data-cancel-reply]')?.addEventListener('click', () => {
    (form.elements.namedItem('parentId') as HTMLInputElement).value = '';
    form.querySelector<HTMLElement>('[data-reply-label]')!.hidden = true;
    write(`${prefix}:draft`, values());
  });
  if (form) {
    form.querySelector<HTMLButtonElement>('[type=submit]')!.disabled = false;
    const draft = parse<Partial<CommentInput>>(read(`${prefix}:draft`));
    if (draft) fill(draft);
    pending = parse<CommentInput>(read(`${prefix}:pending`));
    if (pending) {
      fill(pending);
      setLocked(true);
      status!.textContent =
        '上次发送结果待核对。点击“核对并重试”继续，不会重复提交。';
    } else if (latestReceipt)
      status!.textContent = '上次留言已收到，正在核对审核状态。';
    if ((form.elements.namedItem('parentId') as HTMLInputElement).value) {
      const label = form.querySelector<HTMLElement>('[data-reply-label]')!;
      label.hidden = false;
      label.querySelector('span')!.textContent = '回复先前选择的留言';
    }
    form.addEventListener('input', () => {
      if (!pending) write(`${prefix}:draft`, values());
    });
    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      if (busy) return;
      busy = true;
      const button = form.querySelector<HTMLButtonElement>('[type=submit]')!;
      button.disabled = true;
      try {
        // Persist exact identity and payload before any mutation. Unknown responses retain both.
        if (!pending) {
          const candidate = { ...values(), operationId: crypto.randomUUID() };
          if (!write(`${prefix}:pending`, candidate))
            throw new Error('storage');
          pending = candidate;
          setLocked(true);
        }
        if (!storageAvailable) throw new Error('storage');
        status!.textContent = '正在提交…';
        let receipt: OperationReceipt | null = null;
        try {
          receipt = await request<OperationReceipt>(
            `/api/public/operations/${pending.operationId}`,
          );
        } catch (error) {
          if (!(error instanceof RequestError && error.status === 404))
            throw error;
        }
        if (!receipt)
          receipt = await request<OperationReceipt>(
            `${subjectPath}/comments`,
            'POST',
            pending,
          );
        latestReceipt = receipt;
        write(`${prefix}:receipt`, receipt);
        status!.textContent =
          receipt.status === 'approved'
            ? '留言已发布。'
            : receipt.status === 'hidden'
              ? '这条留言未公开。'
              : '留言已收到，审核后会公开。';
        pending = null;
        remove(`${prefix}:pending`);
        remove(`${prefix}:draft`);
        setLocked(false);
        (form.elements.namedItem('body') as HTMLTextAreaElement).value = '';
        (form.elements.namedItem('parentId') as HTMLInputElement).value = '';
        form.querySelector<HTMLElement>('[data-reply-label]')!.hidden = true;
        if (receipt.status === 'approved') await loadComments(false);
      } catch (error) {
        if (
          error instanceof RequestError &&
          [400, 403, 404, 422].includes(error.status)
        ) {
          status!.textContent = `未能提交：${error.message}。内容已保留。`;
          pending = null;
          remove(`${prefix}:pending`);
          setLocked(false);
        } else if (!storageAvailable) {
          status!.textContent =
            '浏览器未允许保存发送记录。请允许此站点使用本地存储后重试，内容仍在表单中。';
        } else {
          status!.textContent =
            error instanceof RequestError && error.status === 409
              ? '这次发送的信息存在冲突，请保留当前内容并联系博主。'
              : '尚未确认发送结果。内容已保留，请核对并重试。';
        }
      } finally {
        button.disabled = false;
        busy = false;
      }
    });
  }
  function renderComments(comments: PublicComment[], append: boolean) {
    if (!append) list.replaceChildren();
    for (const comment of comments) {
      if (
        Array.from(list.children).some(
          (el) => (el as HTMLElement).dataset.commentId === comment.id,
        )
      )
        continue;
      const li = document.createElement('li');
      li.className = 'comment';
      li.dataset.commentId = comment.id;
      const meta = document.createElement('div');
      meta.className = 'comment-meta';
      const name = document.createElement('strong');
      name.textContent = comment.name;
      meta.append(name);
      if (comment.isAdmin) {
        const admin = document.createElement('span');
        admin.textContent = '博主';
        meta.append(admin);
      }
      const date = document.createElement('time');
      date.dateTime = comment.createdAt;
      date.textContent = new Date(comment.createdAt).toLocaleDateString(
        'zh-CN',
      );
      meta.append(date);
      li.append(meta);
      if (comment.parentId) {
        const reply = document.createElement('p');
        reply.className = 'reply-context';
        reply.textContent = `回复 ${comments.find((c) => c.id === comment.parentId)?.name || '较早的留言'}`;
        li.append(reply);
      }
      const body = document.createElement('p');
      body.className = 'comment-body';
      body.textContent = comment.body;
      li.append(body);
      if (form) {
        const reply = document.createElement('button');
        reply.type = 'button';
        reply.className = 'text-button reply-button';
        reply.dataset.reply = comment.id;
        reply.dataset.name = comment.name;
        reply.textContent = '回复';
        reply.disabled = !!pending;
        li.append(reply);
      }
      list.append(li);
    }
    root.querySelector('[data-no-comments]')?.remove();
    if (!list.children.length) {
      const empty = document.createElement('p');
      empty.dataset.noComments = '';
      empty.className = 'subtle';
      empty.textContent = '还没有留言。';
      list.after(empty);
    }
    root.querySelector<HTMLElement>('[data-comment-count]')!.textContent =
      String(list.children.length || '');
  }
  async function loadComments(append: boolean) {
    const data = await request<{
      comments: PublicComment[];
      nextCursor: string | null;
    }>(
      `${subjectPath}/comments${append && cursor ? `?cursor=${encodeURIComponent(cursor)}` : ''}`,
    );
    renderComments(data.comments, append);
    cursor = data.nextCursor;
    more.hidden = !cursor;
  }
  more.addEventListener('click', async () => {
    more.disabled = true;
    try {
      await loadComments(true);
    } catch {
      connection.textContent = '更多留言暂时加载失败，请重试。';
    } finally {
      more.disabled = false;
    }
  });
  pendingLike = parse<LikeRequest>(read(`${prefix}:like`));
  like.addEventListener('click', async () => {
    like.disabled = true;
    try {
      if (!pendingLike) {
        const candidate = {
          operationId: crypto.randomUUID(),
          liked: !liked,
          sequence: sequence + 1,
        };
        if (!write(`${prefix}:like`, candidate)) throw new Error('storage');
        pendingLike = candidate;
      }
      const data = await request<{
        likes: number;
        liked: boolean;
        sequence: number;
      }>(`${subjectPath}/like`, 'PUT', pendingLike);
      liked = data.liked;
      sequence = data.sequence;
      likes.textContent = String(data.likes);
      like.setAttribute('aria-pressed', String(liked));
      pendingLike = null;
      remove(`${prefix}:like`);
      connection.textContent = '';
    } catch {
      connection.textContent = '喜欢状态尚未确认，再次点击会重试同一次操作。';
    } finally {
      like.disabled = false;
    }
  });
  if (!api) return;
  const snapshotMessage = connection.textContent;
  try {
    const data = await request<{
      snapshot: { likes: number; views: number };
      commentEnabled: boolean;
      liked: boolean;
      likeSequence: number;
    }>(subjectPath);
    liked = data.liked;
    sequence = data.likeSequence;
    likes.textContent = String(data.snapshot.likes);
    views.textContent = String(data.snapshot.views);
    like.setAttribute('aria-pressed', String(liked));
    like.disabled = false;
    if (!data.commentEnabled && form) {
      form.querySelector<HTMLButtonElement>('[type=submit]')!.disabled = true;
      status!.textContent = '博主已关闭此页的新留言。';
    }
    await loadComments(false);
    connection.textContent = '';
    if (latestReceipt && status && !pending && !busy) {
      request<OperationReceipt>(
        `/api/public/operations/${latestReceipt.operationId}`,
      )
        .then((receipt) => {
          latestReceipt = receipt;
          write(`${prefix}:receipt`, receipt);
          if (!pending && !busy) status.textContent = receiptMessage(receipt);
        })
        .catch(() => {
          if (!pending && !busy)
            status.textContent = '上次留言已收到，审核状态暂时无法更新。';
        });
    }
    request<{ views: number }>(`${subjectPath}/view`, 'POST', {})
      .then((data) => {
        views.textContent = String(data.views);
      })
      .catch(() => {});
  } catch {
    connection.textContent = `暂时无法更新留言与统计。${snapshotMessage ?? ''} 已显示的内容仍可阅读。`;
    reconnect.hidden = false;
    if (latestReceipt && status && !pending && !busy)
      status.textContent = '上次留言已收到，审核状态暂时无法更新。';
  }
}
