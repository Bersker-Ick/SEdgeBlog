(() => {
  'use strict';

  const $ = (id) => document.getElementById(id);
  const profiles = {
    compact: '2 GiB · 紧凑',
    standard: '4 GiB · 标准',
    balanced: '8 GiB · 均衡',
    throughput: '16 GiB · 高吞吐',
  };
  const state = {
    status: null,
    csrf: '',
    admin: null,
    step: 0,
    challenge: '',
    recoveryCode: false,
    revision: null,
    dirty: false,
    setupDefaultsLoaded: false,
    busy: false,
    pendingAction: null,
    pendingBackup: null,
  };

  class Failure extends Error {
    constructor(status, code, message) {
      super(message);
      this.status = status;
      this.code = code;
    }
  }

  async function request(path, { method = 'GET', body, admin = false } = {}) {
    const headers = { Accept: 'application/json' };
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    if (method !== 'GET') {
      const csrf = admin ? state.admin?.csrfToken : state.csrf;
      if (csrf) headers['X-CSRF-Token'] = csrf;
    }
    let response;
    try {
      response = await fetch(path, {
        method,
        headers,
        body: body === undefined ? undefined : JSON.stringify(body),
        credentials: 'same-origin',
        cache: 'no-store',
      });
    } catch {
      throw new Failure(
        0,
        'NETWORK',
        '无法连接服务器，请检查网络。提交中的操作可能已经保存，请先重新读取状态核对。',
      );
    }
    const payload = await response.json().catch(() => null);
    if (!response.ok) {
      throw new Failure(
        response.status,
        payload?.error?.code || 'REQUEST_FAILED',
        payload?.error?.message || '服务器暂时无法完成请求。',
      );
    }
    if (
      !payload ||
      typeof payload !== 'object' ||
      (admin && !Object.hasOwn(payload, 'data'))
    ) {
      throw new Failure(
        502,
        'INVALID_RESPONSE',
        '服务器返回了无法读取的结果，请重新读取状态后核对。',
      );
    }
    return admin ? payload.data : payload;
  }

  function notice(message) {
    $('notice').textContent = message || '';
    $('notice').hidden = !message;
  }

  function clearError() {
    $('error').hidden = true;
    $('error-detail').textContent = '';
  }

  function showError(error, context) {
    if ($('notice').textContent.startsWith('正在')) notice('');
    const messages = {
      AUTH_INVALID: '用户名、密码或验证信息不正确，请检查后重试。',
      AUTH_REQUIRED: '登录已失效，请重新登录后继续。',
      TOKEN_INVALID: '凭证不正确或已过期，请从服务器重新取得。',
      RATE_LIMIT: '操作过于频繁，请稍等片刻后重试。',
      CSRF: '会话已失效，请重新登录后继续。',
      CHALLENGE_INVALID: '此次登录验证已失效，请重新输入账号密码。',
      NETWORK: '连接已中断。请检查网络，再读取状态核对操作结果。',
      REVISION_CONFLICT:
        '配置已被其他操作更新。当前输入已保留，请核对最新配置后再保存。',
      CONFLICT: '配置或安装状态已经变化，请重新读取状态后核对。',
      STEP_UP_REQUIRED: '请先验证身份，再继续此操作。',
    };
    $('error-message').textContent =
      messages[error.code] || context || '操作未完成，请检查详情后重试。';
    $('error-detail').textContent = error.message || '暂时无法获取详细信息。';
    $('error').hidden = false;
    $('error').focus();
  }

  function updateAvailability() {
    const status = state.status;
    document.querySelectorAll('[data-action]').forEach((button) => {
      button.disabled =
        state.busy ||
        !status?.authenticated ||
        (button.dataset.action === 'start' && status.coreRunning === true) ||
        (['stop', 'restart'].includes(button.dataset.action) &&
          status.processRunning !== true);
    });
    const backupAllowed = state.admin?.role === 'owner';
    $('backup-create').disabled = state.busy || !backupAllowed;
    $('backup-refresh').disabled = state.busy || !backupAllowed;
    document.querySelectorAll('[data-backup-download]').forEach((button) => {
      button.disabled = state.busy || !backupAllowed;
    });
  }

  async function perform(operation, context) {
    if (state.busy) return;
    state.busy = true;
    clearError();
    const buttons = [...document.querySelectorAll('button:not(:disabled)')];
    buttons.forEach((button) => {
      button.disabled = true;
    });
    $('main').setAttribute('aria-busy', 'true');
    try {
      await operation();
    } catch (error) {
      showError(error, context);
    } finally {
      state.busy = false;
      buttons.forEach((button) => {
        button.disabled = false;
      });
      $('main').removeAttribute('aria-busy');
      $('loading').hidden = true;
      updateAvailability();
    }
  }

  function mountSettings(container, prefix) {
    const fragment = $('settings-template').content.cloneNode(true);
    fragment.querySelectorAll('[data-field]').forEach((input) => {
      input.id = `${prefix}-${input.dataset.field}`;
      input.name = input.dataset.field;
      input.addEventListener('input', () => input.setCustomValidity(''));
    });
    fragment.querySelectorAll('[data-label]').forEach((label) => {
      label.htmlFor = `${prefix}-${label.dataset.label}`;
    });
    fragment.querySelector('[data-help="profile"]').id =
      `${prefix}-profile-help`;
    fragment
      .querySelector('[data-field="profile"]')
      .setAttribute('aria-describedby', `${prefix}-profile-help`);
    $(container).append(fragment);
  }

  function fillSettings(prefix, settings) {
    for (const key of [
      'siteTitle',
      'siteUrl',
      'adminOrigin',
      'previewOrigin',
      'profile',
    ]) {
      $(`${prefix}-${key}`).value =
        settings?.[key] ??
        ({
          siteTitle: '我的博客',
          adminOrigin: location.origin,
          profile: 'compact',
        }[key] ||
          '');
    }
  }

  function readSettings(prefix) {
    const result = {};
    for (const key of [
      'siteTitle',
      'siteUrl',
      'adminOrigin',
      'previewOrigin',
      'profile',
    ]) {
      result[key] = $(`${prefix}-${key}`).value.trim();
    }
    return result;
  }

  function validateSettings(prefix) {
    for (const key of ['adminOrigin', 'previewOrigin']) {
      const input = $(`${prefix}-${key}`);
      input.setCustomValidity('');
      if (!input.value.trim()) continue;
      if (
        key === 'previewOrigin' &&
        !/^https?:\/\/\{id\}\./.test(input.value.trim())
      ) {
        input.setCustomValidity(
          '预览地址需以 https://{id}. 或本机 http://{id}. 开头，例如 https://{id}.preview.example.com。',
        );
        continue;
      }
      try {
        const value =
          key === 'previewOrigin'
            ? input.value.trim().replace('{id}', 'example')
            : input.value.trim();
        const url = new URL(value);
        if (
          !['http:', 'https:'].includes(url.protocol) ||
          url.username ||
          url.password ||
          url.search ||
          url.hash ||
          url.pathname !== '/'
        )
          throw new Error();
      } catch {
        input.setCustomValidity(
          '请填写完整的 HTTP 或 HTTPS 来源地址，不含路径、参数或账号信息。',
        );
      }
    }
    const site = $(`${prefix}-siteUrl`);
    site.setCustomValidity('');
    if (site.value.trim()) {
      try {
        const url = new URL(site.value.trim());
        if (
          !['https:', 'http:'].includes(url.protocol) ||
          url.username ||
          url.password
        )
          throw new Error();
      } catch {
        site.setCustomValidity('请填写 HTTP 或 HTTPS 网站地址。');
      }
    }
    const form = prefix === 'new' ? $('setup-form') : $('settings-form');
    return form.reportValidity();
  }

  function renderChecks(container, checks) {
    const list = document.createElement('ul');
    list.className = 'checks';
    for (const check of checks || []) {
      const row = document.createElement('li');
      row.className = 'check';
      const status = document.createElement('span');
      const kind = ['ok', 'warning', 'error'].includes(check.state)
        ? check.state
        : 'warning';
      status.className = `check-state ${kind}`;
      status.textContent = { ok: '正常', warning: '待处理', error: '不可用' }[
        kind
      ];
      const body = document.createElement('div');
      const label = document.createElement('strong');
      label.textContent = check.label;
      body.append(label);
      if (check.message) {
        const message = document.createElement('p');
        message.textContent = check.message;
        body.append(message);
      }
      row.append(status, body);
      list.append(row);
    }
    $(container).replaceChildren(list);
  }

  function render() {
    const status = state.status;
    if (!status) return;
    ['setup-unlock', 'login', 'setup', 'maintenance'].forEach((id) => {
      $(id).hidden = true;
    });
    $('logout').hidden = !status.authenticated && !state.admin;
    $('admin-link').hidden =
      !status.installed || status.adminAvailable !== true;
    $('page-title').textContent = status.installed ? '网站维护' : '安装博客';
    document.title = `${$('page-title').textContent} · SEdgeBlog`;
    if (!status.authenticated) {
      $(status.installed ? 'login' : 'setup-unlock').hidden = false;
      return;
    }
    if (!status.installed && status.purpose === 'setup') {
      if (!state.setupDefaultsLoaded) {
        fillSettings('new', status.settings);
        state.setupDefaultsLoaded = true;
      }
      $('new-profile').disabled = status.profileLocked === true;
      $('new-profile-help').textContent = status.profileLocked
        ? '安装工具已按此档位准备服务器资源。完成安装后，可以在维护页调整。'
        : '按服务器可用资源选择。调整容器资源限制还需在服务器应用配置。';
      $('setup').hidden = false;
      renderChecks('setup-checks', status.checks);
      return;
    }
    $('maintenance').hidden = false;
    renderChecks('health-checks', status.checks);
    $('core-summary').textContent = status.coreRunning
      ? status.adminAvailable
        ? '服务正在运行，可以进入写作后台。'
        : '服务正在运行，写作后台页面暂时不可用。可以在此检查配置。'
      : status.authAvailable
        ? '写作服务尚未启动。可以在此检查配置、登录和管理备份。'
        : '服务尚未运行。检查下方状态，修正配置后启动服务。';
    if (!state.dirty && status.settings) {
      fillSettings('current', status.settings);
      state.revision = status.revision;
      $('settings-state').textContent = '当前保存的配置。';
    } else if (state.dirty && state.revision !== status.revision) {
      $('settings-state').textContent =
        '配置已被其他操作更新。当前输入已保留；请先核对，再重新载入配置。';
    }
    if (!status.authAvailable) {
      $('backup-message').textContent =
        '服务启动后才能读取或创建备份。请先处理上方运行状态。';
    } else if (!state.admin) {
      $('backup-message').textContent =
        '备份包含私有数据，需要使用博客所有者账号登录。服务恢复后，请退出恢复维护并用账号登录。';
    } else if (!$('backup-list').children.length) {
      $('backup-message').textContent =
        '读取已有备份，或创建一份新的完整备份。';
    }
    updateAvailability();
  }

  async function refresh(replaceSettings = false) {
    const status = await request('/api/installation/status');
    if (replaceSettings) state.dirty = false;
    state.status = status;
    state.csrf = status.csrfToken || '';
    if (
      status.installed &&
      status.authenticated &&
      status.authAvailable !== false
    ) {
      try {
        const session = await request('/api/admin/session', { admin: true });
        state.admin = session.role === 'owner' ? session : null;
      } catch {
        state.admin = null;
      }
    } else {
      state.admin = null;
    }
    render();
  }

  async function unlock(purpose) {
    const field = purpose === 'setup' ? $('setup-token') : $('recovery-token');
    const result = await request('/api/installation/unlock', {
      method: 'POST',
      body: { token: field.value.trim() },
    });
    field.value = '';
    state.csrf = result.csrfToken;
    await refresh();
    if (purpose === 'setup') $('setup-username').focus();
    else $('page-title').scrollIntoView();
  }

  function setStep(step) {
    state.step = step;
    ['account-step', 'site-step', 'review-step'].forEach((id, index) => {
      $(id).hidden = index !== step;
      $(id).disabled = index !== step;
    });
    document.querySelectorAll('.steps li').forEach((item, index) => {
      if (index === step) item.setAttribute('aria-current', 'step');
      else item.removeAttribute('aria-current');
    });
    $('setup-prev').hidden = step === 0;
    $('setup-next').hidden = step === 2;
    $('setup-submit').hidden = step !== 2;
    if (step === 2) {
      const settings = readSettings('new');
      const values = [
        ['管理员', $('setup-username').value],
        ['站点名称', settings.siteTitle],
        ['读者访问地址', settings.siteUrl || '稍后配置'],
        ['管理后台地址', settings.adminOrigin],
        ['主题预览地址', settings.previewOrigin || '稍后配置'],
        ['资源档位', profiles[settings.profile]],
      ];
      $('setup-review').replaceChildren();
      for (const [name, value] of values) {
        const dt = document.createElement('dt');
        const dd = document.createElement('dd');
        dt.textContent = name;
        dd.textContent = value;
        $('setup-review').append(dt, dd);
      }
      $('setup-submit').focus();
    } else $(step ? 'new-siteTitle' : 'setup-username').focus();
  }

  function nextStep() {
    if (state.step === 0) {
      $('setup-password-confirm').setCustomValidity(
        $('setup-password').value === $('setup-password-confirm').value
          ? ''
          : '两次密码不一致，请重新输入。',
      );
      if (!$('setup-form').reportValidity()) return;
    }
    if (state.step === 1 && !validateSettings('new')) return;
    setStep(Math.min(2, state.step + 1));
  }

  async function acceptLogin(result) {
    if (result.next) {
      notice('');
      state.challenge = result.challengeId;
      $('login-password').value = '';
      $('login-form').hidden = true;
      $('mfa-form').hidden = false;
      $('mfa-code').focus();
      return;
    }
    if (result.role !== 'owner')
      throw new Failure(
        403,
        'OWNER_REQUIRED',
        '此页面需要博客所有者账号。当前账号可以返回写作后台继续使用。',
      );
    state.admin = result;
    state.challenge = '';
    $('login-password').value = '';
    $('mfa-code').value = '';
    $('login-form').hidden = false;
    $('mfa-form').hidden = true;
    notice(
      result.recoveryRequired
        ? '已使用恢复码登录。创建或下载备份前，还需使用动态口令或通行密钥验证。'
        : '已登录。',
    );
    await refresh();
  }

  function fromBase64(value) {
    const text = value.replace(/-/g, '+').replace(/_/g, '/');
    return Uint8Array.from(atob(text), (char) => char.charCodeAt(0));
  }

  function toBase64(value) {
    return btoa(String.fromCharCode(...new Uint8Array(value)))
      .replace(/\+/g, '-')
      .replace(/\//g, '_')
      .replace(/=+$/, '');
  }

  async function assertion(options) {
    if (!window.PublicKeyCredential || !navigator.credentials)
      throw new Error('此浏览器无法使用通行密钥，请使用账号密码登录。');
    const publicKey = PublicKeyCredential.parseRequestOptionsFromJSON
      ? PublicKeyCredential.parseRequestOptionsFromJSON(options)
      : {
          ...options,
          challenge: fromBase64(options.challenge),
          allowCredentials: options.allowCredentials?.map((item) => ({
            ...item,
            id: fromBase64(item.id),
          })),
        };
    let credential;
    try {
      credential = await navigator.credentials.get({ publicKey });
    } catch (error) {
      if (error.name === 'NotAllowedError')
        throw new Error('通行密钥验证已取消，可重新尝试或使用其他验证方式。');
      throw error;
    }
    if (!credential) throw new Error('未取得通行密钥验证结果。');
    if (credential.toJSON) return credential.toJSON();
    return {
      id: credential.id,
      rawId: toBase64(credential.rawId),
      type: credential.type,
      authenticatorAttachment: credential.authenticatorAttachment,
      clientExtensionResults: credential.getClientExtensionResults(),
      response: {
        clientDataJSON: toBase64(credential.response.clientDataJSON),
        authenticatorData: toBase64(credential.response.authenticatorData),
        signature: toBase64(credential.response.signature),
        userHandle: credential.response.userHandle
          ? toBase64(credential.response.userHandle)
          : null,
      },
    };
  }

  async function performAction(action) {
    const result = await request('/api/installation/action', {
      method: 'POST',
      body: { action },
    });
    if (action === 'rollback') state.dirty = false;
    notice(result.message || '操作已提交，请查看最新运行状态。');
    await refresh();
  }

  function renderBackups(backups) {
    if (!Array.isArray(backups))
      throw new Error('无法读取备份列表，请重新加载。');
    $('backup-list').replaceChildren();
    $('backup-message').textContent = backups.length
      ? '已有备份可下载保存。'
      : '还没有备份。创建后可下载到其他设备保存。';
    for (const item of backups) {
      const row = document.createElement('li');
      const info = document.createElement('div');
      const title = document.createElement('p');
      const date = new Date(item.createdAt);
      title.textContent = Number.isNaN(date.valueOf())
        ? '创建时间未知'
        : date.toLocaleString('zh-CN');
      const details = document.createElement('p');
      details.className = 'hint';
      const size = Number(item.size);
      details.textContent = `${item.format === 'tar.gz' ? '完整备份包' : '数据库备份'} · ${Number.isFinite(size) ? `${(size / 1048576).toFixed(2)} MiB` : '大小未知'}`;
      const download = document.createElement('button');
      download.type = 'button';
      download.textContent = '下载备份';
      download.dataset.backupDownload = '';
      download.addEventListener('click', () =>
        backupOperation(() => downloadBackup(item)),
      );
      info.append(title, details);
      row.append(info, download);
      $('backup-list').append(row);
    }
  }

  async function loadBackups() {
    renderBackups(await request('/api/admin/backups', { admin: true }));
  }

  async function downloadBackup(item) {
    const response = await fetch(
      `/api/admin/backups/${encodeURIComponent(item.id)}`,
      { credentials: 'same-origin', cache: 'no-store' },
    );
    if (!response.ok) {
      const payload = await response.json().catch(() => null);
      throw new Failure(
        response.status,
        payload?.error?.code || 'DOWNLOAD_FAILED',
        payload?.error?.message || '下载未完成，请重新登录后重试。',
      );
    }
    const objectURL = URL.createObjectURL(await response.blob());
    const link = document.createElement('a');
    link.href = objectURL;
    link.download = `sedgeblog-${String(item.id).replace(/[^a-zA-Z0-9_-]/g, '')}.${item.format === 'tar.gz' ? 'tar.gz' : 'sqlite'}`;
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(objectURL), 60000);
  }

  function backupOperation(operation) {
    return perform(async () => {
      try {
        await operation();
      } catch (error) {
        if (error.code !== 'STEP_UP_REQUIRED') throw error;
        notice('');
        state.pendingBackup = operation;
        $('stepup-error').hidden = true;
        $('stepup-dialog').showModal();
        $('stepup-password').focus();
      }
    }, '备份操作未完成，请检查详情后重试。');
  }

  async function stepup(passkey) {
    if (state.busy) return;
    state.busy = true;
    const buttons = [...$('stepup-dialog').querySelectorAll('button')];
    buttons.forEach((button) => {
      button.disabled = true;
    });
    $('stepup-error').hidden = true;
    try {
      let body = {
        password: $('stepup-password').value,
        code: $('stepup-code').value.trim(),
      };
      if (passkey) {
        const options = await request('/api/admin/security/step-up', {
          method: 'POST',
          body: { method: 'passkey-options' },
          admin: true,
        });
        body = {
          method: 'passkey',
          challengeId: options.challengeId,
          response: await assertion(options.options),
        };
      }
      await request('/api/admin/security/step-up', {
        method: 'POST',
        body,
        admin: true,
      });
      $('stepup-password').value = '';
      $('stepup-code').value = '';
      const pending = state.pendingBackup;
      state.pendingBackup = null;
      $('stepup-dialog').close();
      if (pending) await pending();
    } catch (error) {
      if ($('stepup-dialog').open) {
        $('stepup-error').textContent =
          error.message || '验证未通过，请重新输入。';
        $('stepup-error').hidden = false;
      } else showError(error, '备份操作未完成，请检查详情后重试。');
    } finally {
      state.busy = false;
      buttons.forEach((button) => {
        button.disabled = false;
      });
      updateAvailability();
    }
  }

  mountSettings('setup-settings-fields', 'new');
  mountSettings('maintenance-settings-fields', 'current');
  fillSettings('new');
  $('setup-password-confirm').addEventListener('input', () =>
    $('setup-password-confirm').setCustomValidity(''),
  );
  $('setup-password').addEventListener('input', () =>
    $('setup-password-confirm').setCustomValidity(''),
  );
  $('setup-unlock-form').addEventListener('submit', (event) => {
    event.preventDefault();
    perform(() => unlock('setup'), '安装凭证未通过，请检查后重试。');
  });
  $('recovery-form').addEventListener('submit', (event) => {
    event.preventDefault();
    perform(
      () => unlock('recovery'),
      '恢复凭证未通过，请检查是否正确或已过期。',
    );
  });
  $('setup-next').addEventListener('click', nextStep);
  $('setup-prev').addEventListener('click', () =>
    setStep(Math.max(0, state.step - 1)),
  );
  $('setup-form').addEventListener('submit', (event) => {
    event.preventDefault();
    if (state.step < 2) {
      nextStep();
      return;
    }
    perform(async () => {
      notice('正在创建博客并启动服务，请稍候…');
      const result = await request('/api/installation/setup', {
        method: 'POST',
        body: {
          username: $('setup-username').value.trim(),
          password: $('setup-password').value,
          settings: readSettings('new'),
        },
      });
      $('login-username').value = $('setup-username').value.trim();
      $('setup-password').value = '';
      $('setup-password-confirm').value = '';
      state.csrf = '';
      notice(result.message || '博客已创建，请使用刚设置的管理员账号登录。');
      await refresh();
    }, '安装未完成。输入已保留，请检查详情并重新读取状态后继续。');
  });
  $('login-form').addEventListener('submit', (event) => {
    event.preventDefault();
    perform(
      async () =>
        acceptLogin(
          await request('/api/auth/login', {
            method: 'POST',
            admin: true,
            body: {
              username: $('login-username').value.trim(),
              password: $('login-password').value,
            },
          }),
        ),
      '无法登录，请检查账号或使用服务器恢复凭证。',
    );
  });
  $('mfa-form').addEventListener('submit', (event) => {
    event.preventDefault();
    perform(
      async () =>
        acceptLogin(
          await request('/api/auth/mfa/verify', {
            method: 'POST',
            admin: true,
            body: {
              challengeId: state.challenge,
              code: $('mfa-code').value.trim(),
              recovery: state.recoveryCode,
            },
          }),
        ),
      '验证未通过，请检查动态口令或恢复码后重试。',
    );
  });
  $('mfa-toggle').addEventListener('click', () => {
    state.recoveryCode = !state.recoveryCode;
    $('mfa-label').textContent = state.recoveryCode
      ? '一次性恢复码'
      : '身份验证器动态口令';
    $('mfa-code').inputMode = state.recoveryCode ? 'text' : 'numeric';
    $('mfa-code').autocomplete = state.recoveryCode ? 'off' : 'one-time-code';
    $('mfa-code').value = '';
    $('mfa-toggle').textContent = state.recoveryCode
      ? '使用动态口令'
      : '使用一次性恢复码';
    $('mfa-code').focus();
  });
  $('mfa-back').addEventListener('click', () => {
    state.challenge = '';
    $('mfa-code').value = '';
    $('mfa-form').hidden = true;
    $('login-form').hidden = false;
    clearError();
    $('login-username').focus();
  });
  $('passkey-login').addEventListener('click', () =>
    perform(async () => {
      const options = await request('/api/auth/passkeys/options', {
        method: 'POST',
        body: {},
        admin: true,
      });
      const response = await assertion(options.options);
      await acceptLogin(
        await request('/api/auth/passkeys/verify', {
          method: 'POST',
          body: { challengeId: options.challengeId, response },
          admin: true,
        }),
      );
    }, '通行密钥登录未完成，可检查详情或使用账号密码。'),
  );
  ['retry-status', 'refresh'].forEach((id) =>
    $(id).addEventListener('click', () =>
      perform(refresh, '无法读取状态，请检查服务器连接后重试。'),
    ),
  );
  $('settings-form').addEventListener('input', () => {
    state.dirty = true;
    $('settings-state').textContent = '有尚未保存的修改。';
  });
  $('settings-form').addEventListener('submit', (event) => {
    event.preventDefault();
    if (!validateSettings('current')) return;
    perform(async () => {
      notice('正在保存配置并检查服务…');
      const result = await request('/api/installation/settings', {
        method: 'PUT',
        body: {
          baseRevision: state.revision,
          settings: readSettings('current'),
        },
      });
      state.revision = result.revision;
      state.dirty = false;
      notice(
        result.message ||
          (result.applied
            ? '配置已应用。'
            : '配置已保存，尚未应用。请检查运行状态。'),
      );
      await refresh();
    }, '配置未能应用。当前输入已保留，请查看详情。');
  });
  $('settings-reload').addEventListener('click', () => {
    state.pendingAction = 'reload';
    if (!state.dirty) {
      perform(refresh);
      return;
    }
    $('action-title').textContent = '重新载入配置';
    $('action-impact').textContent =
      '这会替换表单中尚未保存的修改，重新读取当前服务器配置。';
    $('action-confirm').textContent = '重新载入';
    $('action-dialog').showModal();
  });
  document.querySelectorAll('[data-action]').forEach((button) =>
    button.addEventListener('click', () => {
      const action = button.dataset.action;
      if (action === 'start') {
        perform(() => performAction(action), '服务未能启动，请检查运行状态。');
        return;
      }
      state.pendingAction = action;
      const copy = {
        stop: [
          '停止服务',
          '停止后暂时无法写作、评论或创建备份。已发布的静态网站仍可由发布平台提供。',
        ],
        restart: [
          '重启服务',
          '重启期间后台和正在处理的任务会短暂中断，请先保存其他页面的编辑。',
        ],
        rollback: [
          '恢复上一次配置',
          '将切换至上一份配置并重启服务。文章和数据库不会回退。',
        ],
      }[action];
      $('action-title').textContent = copy[0];
      $('action-impact').textContent = copy[1];
      $('action-confirm').textContent = copy[0];
      $('action-dialog').showModal();
    }),
  );
  $('action-cancel').addEventListener('click', () =>
    $('action-dialog').close(),
  );
  $('action-confirm').addEventListener('click', () => {
    const action = state.pendingAction;
    state.pendingAction = null;
    $('action-dialog').close();
    perform(async () => {
      if (action === 'reload') {
        await refresh(true);
      } else await performAction(action);
    }, '操作未完成，请检查运行状态后重试。');
  });
  $('backup-refresh').addEventListener('click', () =>
    backupOperation(loadBackups),
  );
  $('backup-create').addEventListener('click', () =>
    backupOperation(async () => {
      notice('正在创建备份，请稍候…');
      const backup = await request('/api/admin/backups', {
        method: 'POST',
        body: {},
        admin: true,
      });
      notice('备份已创建，请下载到私有位置保存。');
      await loadBackups();
      if (
        backup.runtimeRecovery?.required?.some(
          (digest) =>
            !backup.runtimeRecovery.preservedDescriptors?.includes(digest),
        )
      ) {
        notice('备份已创建。部分主题构建环境还需在服务器另存，恢复时会用到。');
      }
    }),
  );
  $('stepup-form').addEventListener('submit', (event) => {
    event.preventDefault();
    stepup(false);
  });
  $('stepup-passkey').addEventListener('click', () => stepup(true));
  $('stepup-cancel').addEventListener('click', () =>
    $('stepup-dialog').close(),
  );
  $('stepup-dialog').addEventListener('close', () => {
    if (state.pendingBackup) notice('已取消本次备份操作。');
    state.pendingBackup = null;
    $('stepup-password').value = '';
    $('stepup-code').value = '';
  });
  $('logout').addEventListener('click', () =>
    perform(async () => {
      await request('/api/installation/logout', { method: 'POST', body: {} });
      if (state.admin)
        await request('/api/auth/logout', {
          method: 'POST',
          body: {},
          admin: true,
        });
      state.admin = null;
      state.csrf = '';
      $('backup-list').replaceChildren();
      notice('已退出登录。');
      await refresh();
    }, '退出未完成，请检查连接后重试。'),
  );
  window.addEventListener('beforeunload', (event) => {
    if (state.dirty) {
      event.preventDefault();
      event.returnValue = '';
    }
  });
  perform(refresh, '无法读取安装状态，请检查服务器连接后重试。');
})();
