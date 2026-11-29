<script setup lang="ts">
import { ref, onMounted, computed, watch } from 'vue';
import { useRoute } from 'vue-router';
import {
  startAuthentication,
  startRegistration,
} from '@simplewebauthn/browser';
import QRCode from 'qrcode';
import type {
  SecurityOverview,
  SecurityEvent,
  SecuritySession,
} from '@sedge/contracts';
import { api, send, session, dateText, downloadLocal } from '../api';
import ErrorMessage from '../components/ErrorMessage.vue';
import { confirmAction } from '../confirmation';
const route = useRoute();
const returnTo = computed(() =>
  typeof route.query.returnTo === 'string' &&
  route.query.returnTo.startsWith('/') &&
  !route.query.returnTo.startsWith('//') &&
  !route.query.returnTo.startsWith('/security')
    ? route.query.returnTo
    : null,
);
const data = ref<SecurityOverview | null>(null),
  events = ref<SecurityEvent[]>([]),
  error = ref<unknown>(null),
  busy = ref(false),
  notice = ref('');
const password = ref(''),
  code = ref(''),
  verified = ref(false),
  setup = ref<{ challengeId: string; uri: string; secret: string } | null>(
    null,
  ),
  qr = ref(''),
  codes = ref<string[]>([]),
  name = ref(''),
  email = ref(''),
  emailChallenge = ref(''),
  emailCode = ref('');
type PasskeyAuthOptionsReply = {
  challengeId: string;
  options: Parameters<typeof startAuthentication>[0]['optionsJSON'];
};
type PasskeyRegOptionsReply = {
  challengeId: string;
  options: Parameters<typeof startRegistration>[0]['optionsJSON'];
};
type SessionReply = { session?: SecuritySession };
type RecoveryCodesReply = {
  session?: SecuritySession;
  recoveryCodes: string[];
};
type ChallengeReply = { challengeId: string };
type AccountSession = {
  id: string;
  expiresAt: string;
  current: boolean;
  authTime?: string;
  authMethod?: string;
  deviceLabel?: string;
};
const activeSessions = ref<AccountSession[]>([]),
  currentPassword = ref(''),
  newPassword = ref(''),
  repeatPassword = ref('');
const mailLabels: Record<string, string> = {
  queued: '待发送',
  sending: '正在发送',
  sent: '已发送',
  unknown: '发送结果未知，请核对收件箱',
  failed: '未发送，请检查邮件服务',
  unavailable: '邮件未配置',
  cancelled: '已取消',
};
const labels: Record<string, string> = {
  login_success: '登录成功',
  login_failed: '登录未通过',
  new_device_login: '从新的浏览器或网络登录',
  failed_login_surge: '短时间内多次登录失败',
  totp_enabled: '启用或更换动态口令',
  totp_removed: '移除动态口令',
  passkey_added: '添加通行密钥',
  passkey_removed: '移除通行密钥',
  recovery_codes_changed: '重新生成恢复码',
  password_changed: '修改密码',
  email_verified: '验证安全邮箱',
  offline_account_recovery: '在服务器恢复登录方式',
  restore_security_confirmed: '完成备份恢复后的安全检查',
};
async function load() {
  const account = session.value?.accountId;
  const [overview, history, sessions] = await Promise.all([
    api<SecurityOverview>('/admin/security'),
    api<SecurityEvent[]>('/admin/security/events'),
    api<AccountSession[]>('/admin/account/sessions'),
  ]);
  if (account !== session.value?.accountId) return;
  data.value = overview;
  if (
    overview.emailVerification &&
    Date.parse(overview.emailVerification.expiresAt) > Date.now()
  )
    emailChallenge.value = overview.emailVerification.challengeId;
  events.value = history;
  activeSessions.value = sessions;
}
async function action(fn: () => Promise<void>) {
  busy.value = true;
  error.value = null;
  notice.value = '';
  try {
    await fn();
  } catch (e) {
    error.value = e;
  } finally {
    busy.value = false;
  }
}
function accept(s?: SecuritySession) {
  if (s) session.value = s;
}
async function stepup(passkey = false) {
  await action(async () => {
    if (passkey) {
      const options = await send<PasskeyAuthOptionsReply>(
          '/admin/security/step-up',
          'POST',
          {
            method: 'passkey-options',
          },
        ),
        response = await startAuthentication({ optionsJSON: options.options });
      await send('/admin/security/step-up', 'POST', {
        method: 'passkey',
        challengeId: options.challengeId,
        response,
      });
    } else
      await send('/admin/security/step-up', 'POST', {
        password: password.value,
        code: code.value,
      });
    password.value = '';
    code.value = '';
    verified.value = true;
    notice.value = '验证通过，五分钟内可更改登录方式。';
  });
}
async function beginTotp() {
  await action(async () => {
    setup.value = await send<{
      challengeId: string;
      uri: string;
      secret: string;
    }>('/admin/security/totp/setup', 'POST');
    qr.value = await QRCode.toDataURL(setup.value.uri);
    code.value = '';
  });
}
async function confirmTotp() {
  if (!setup.value) return;
  const challengeId = setup.value.challengeId;
  await action(async () => {
    const result = await send<RecoveryCodesReply>(
      '/admin/security/totp/confirm',
      'POST',
      {
        challengeId,
        code: code.value,
      },
    );
    accept(result.session);
    codes.value = result.recoveryCodes;
    setup.value = null;
    qr.value = '';
    code.value = '';
    await load();
  });
}
async function removeTotp() {
  if (!(await confirmAction('移除动态口令？当前恢复码也会失效。'))) return;
  await action(async () => {
    const result = await send<SessionReply>('/admin/security/totp', 'DELETE');
    accept(result.session);
    verified.value = false;
    await load();
  });
}
async function rotateCodes() {
  if (!(await confirmAction('重新生成恢复码？此前保存的恢复码将全部失效。')))
    return;
  await action(async () => {
    const result = await send<RecoveryCodesReply>(
      '/admin/security/recovery-codes/rotate',
      'POST',
    );
    codes.value = result.recoveryCodes;
    accept(result.session);
    await load();
  });
}
async function addKey() {
  await action(async () => {
    const opt = await send<PasskeyRegOptionsReply>(
        '/admin/security/passkeys/options',
        'POST',
      ),
      response = await startRegistration({ optionsJSON: opt.options });
    const result = await send<SessionReply>(
      '/admin/security/passkeys/verify',
      'POST',
      {
        challengeId: opt.challengeId,
        response,
        name: name.value || '我的通行密钥',
      },
    );
    accept(result.session);
    name.value = '';
    await load();
  });
}
async function removeKey(id: string) {
  if (
    !(await confirmAction('移除此通行密钥？其他设备上的对应密钥将不能再登录。'))
  )
    return;
  await action(async () => {
    accept(
      (
        await send<SessionReply>(
          `/admin/security/passkeys/${encodeURIComponent(id)}`,
          'DELETE',
        )
      ).session,
    );
    await load();
  });
}
async function renameKey(id: string, name: string) {
  await action(async () => {
    await send(`/admin/security/passkeys/${encodeURIComponent(id)}`, 'PATCH', {
      name,
    });
    notice.value = '名称已保存。';
  });
}
async function requestEmail() {
  await action(async () => {
    const r = await send<ChallengeReply>('/admin/security/email/request', 'POST', {
      email: email.value,
    });
    emailChallenge.value = r.challengeId;
    await load();
    notice.value = '验证邮件已排队，请收到后输入验证码。';
  });
}
async function confirmEmail() {
  await action(async () => {
    await send('/admin/security/email/confirm', 'POST', {
      challengeId: emailChallenge.value,
      code: emailCode.value.trim(),
    });
    emailChallenge.value = '';
    emailCode.value = '';
    await load();
    notice.value = '安全邮箱已更新。';
  });
}
async function changePassword() {
  if (newPassword.value !== repeatPassword.value) {
    error.value = new Error('两次输入的新密码不一致。');
    return;
  }
  if (
    !(await confirmAction('修改密码后，此账号的所有设备都需要重新登录。继续？'))
  )
    return;
  await action(async () => {
    await send('/admin/accounts/password', 'PUT', {
      currentPassword: currentPassword.value,
      password: newPassword.value,
    });
    currentPassword.value = '';
    newPassword.value = '';
    repeatPassword.value = '';
    session.value = null;
  });
}
async function endSession(item: AccountSession) {
  if (
    !(await confirmAction(
      item.current ? '结束当前会话并重新登录？' : '结束这个设备的登录会话？',
    ))
  )
    return;
  await action(async () => {
    await send(
      `/admin/account/sessions/${encodeURIComponent(item.id)}`,
      'DELETE',
    );
    if (item.current) session.value = null;
    else {
      await load();
      notice.value = '会话已结束。';
    }
  });
}
watch(
  () => session.value?.accountId,
  (value, previous) => {
    if (value === previous) return;
    data.value = null;
    events.value = [];
    activeSessions.value = [];
    codes.value = [];
    setup.value = null;
    qr.value = '';
    password.value = '';
    code.value = '';
    currentPassword.value = '';
    newPassword.value = '';
    repeatPassword.value = '';
    emailCode.value = '';
    emailChallenge.value = '';
    email.value = '';
    verified.value = false;
    if (value) void action(load);
  },
);
onMounted(() => action(load));
</script>
<template>
  <div class="security-page">
    <header class="page-header">
      <h1>账号安全</h1>
      <button :disabled="busy" @click="action(load)">刷新</button>
    </header>
    <ErrorMessage :error="error" />
    <p v-if="notice" role="status">{{ notice }}</p>
    <template v-if="data"
      ><p v-if="data.recoveryRequired" class="notice">
        本次使用恢复码登录。请验证现有动态口令或通行密钥后更新恢复方式；设备已丢失时，请站点所有者在服务器恢复账号。
      </p>
      <section>
        <h2>验证身份</h2>
        <p class="muted">更改登录方式和执行敏感操作前，请完成一次验证。</p>
        <form @submit.prevent="stepup()">
          <label v-if="data.totpEnabled"
            >动态口令<input
              v-model="code"
              inputmode="numeric"
              autocomplete="one-time-code"
              required /></label
          ><label v-else-if="!data.strongFactor"
            >当前密码<input
              v-model="password"
              type="password"
              autocomplete="current-password"
              required /></label
          ><button
            v-if="data.totpEnabled || !data.strongFactor"
            :disabled="busy"
          >
            验证</button
          ><button
            v-if="data.passkeys.length"
            type="button"
            :disabled="busy"
            @click="stepup(true)"
          >
            使用通行密钥验证</button
          ><span v-if="verified" role="status">已验证</span
          ><RouterLink v-if="verified && returnTo" :to="returnTo"
            >返回继续操作</RouterLink
          >
        </form>
      </section>
      <section>
        <h2>动态口令</h2>
        <p>
          {{
            data.totpEnabled
              ? '已启用，每次密码登录后还需输入动态口令。'
              : '尚未启用。启用后，密码登录还需身份验证器中的六位口令。'
          }}
        </p>
        <p v-if="!data.keyAvailable" class="notice">
          身份验证器暂不可配置，请联系站点所有者检查密钥；已有通行密钥仍可使用。
        </p>
        <div class="actions">
          <button :disabled="busy || !data.keyAvailable" @click="beginTotp">
            {{ data.totpEnabled ? '更换身份验证器' : '设置身份验证器' }}</button
          ><button v-if="data.totpEnabled" :disabled="busy" @click="removeTotp">
            移除动态口令
          </button>
        </div>
        <form v-if="setup" @submit.prevent="confirmTotp">
          <p>在身份验证器中扫描二维码，然后输入生成的六位口令。</p>
          <img :src="qr" alt="身份验证器登记二维码" width="200" height="200" />
          <details>
            <summary>无法扫码时手动输入</summary>
            <code class="secret">{{ setup.secret }}</code>
          </details>
          <label
            >动态口令<input
              v-model="code"
              inputmode="numeric"
              autocomplete="one-time-code"
              required /></label
          ><button class="primary" :disabled="busy">验证并启用</button
          ><button
            type="button"
            @click="
              setup = null;
              qr = '';
              code = '';
            "
          >
            取消
          </button>
        </form>
      </section>
      <section>
        <h2>通行密钥</h2>
        <p v-if="!data.passkeys.length" class="muted">
          添加后可用设备解锁方式登录。
        </p>
        <ul class="key-list">
          <li v-for="key in data.passkeys" :key="key.id">
            <label>名称<input v-model="key.name" maxlength="80" /></label
            ><span>最近使用：{{ dateText(key.lastUsedAt) }}</span
            ><button :disabled="busy" @click="renameKey(key.id, key.name)">
              保存名称</button
            ><button :disabled="busy" @click="removeKey(key.id)">移除</button>
          </li>
        </ul>
        <form @submit.prevent="addKey">
          <label
            >新密钥名称<input
              v-model="name"
              maxlength="80"
              placeholder="例如：随身电脑" /></label
          ><button :disabled="busy">添加通行密钥</button>
        </form>
      </section>
      <section v-if="data.totpEnabled">
        <h2>恢复码</h2>
        <p>
          剩余
          {{ data.recoveryRemaining }}
          个。无法使用身份验证器时，在输入密码后使用一次性恢复码登录。
        </p>
        <button :disabled="busy" @click="rotateCodes">重新生成恢复码</button>
      </section>
      <section v-if="codes.length" class="recovery-codes">
        <h2>保存这组恢复码</h2>
        <p>每个码只能使用一次。关闭后无法再次查看，请保存在安全的离线位置。</p>
        <pre>{{ codes.join('\n') }}</pre>
        <button
          @click="
            downloadLocal('SEdgeBlog-recovery-codes.txt', codes.join('\n'))
          "
        >
          下载恢复码</button
        ><button @click="codes = []">我已保存，关闭</button>
      </section>
      <section>
        <h2>安全邮箱</h2>
        <p>{{ data.verifiedEmail || '尚未设置' }}</p>
        <p v-if="!data.smtpConfigured" class="muted">
          邮件服务尚未配置，安全活动仍可在下方查看。
        </p>
        <p v-if="data.emailVerification" class="muted">
          验证邮件：{{
            mailLabels[data.emailVerification.state] || '请刷新核对'
          }}；有效期至 {{ dateText(data.emailVerification.expiresAt) }}
        </p>
        <form @submit.prevent="requestEmail">
          <label
            >邮箱地址<input
              v-model="email"
              type="email"
              autocomplete="email"
              required /></label
          ><button :disabled="busy || !data.smtpConfigured">
            发送验证邮件
          </button>
        </form>
        <form v-if="emailChallenge" @submit.prevent="confirmEmail">
          <label
            >邮件验证码<input
              v-model="emailCode"
              autocomplete="one-time-code"
              required /></label
          ><button :disabled="busy">确认邮箱</button>
        </form>
      </section>
      <section>
        <h2>修改密码</h2>
        <form @submit.prevent="changePassword">
          <label
            >当前密码<input
              v-model="currentPassword"
              type="password"
              autocomplete="current-password"
              required /></label
          ><label
            >新密码<input
              v-model="newPassword"
              type="password"
              autocomplete="new-password"
              minlength="12"
              maxlength="200"
              required /></label
          ><label
            >再次输入新密码<input
              v-model="repeatPassword"
              type="password"
              autocomplete="new-password"
              minlength="12"
              maxlength="200"
              required /></label
          ><button :disabled="busy">修改并重新登录</button>
        </form>
      </section>
      <section>
        <h2>登录中的设备</h2>
        <div class="table-wrap">
          <table>
            <thead>
              <tr>
                <th>设备</th>
                <th>登录时间</th>
                <th>到期时间</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in activeSessions" :key="item.id">
                <td>
                  {{
                    item.deviceLabel && item.deviceLabel !== 'unknown'
                      ? item.deviceLabel
                      : '浏览器'
                  }}{{ item.current ? '（当前）' : '' }}
                </td>
                <td>{{ dateText(item.authTime) }}</td>
                <td>{{ dateText(item.expiresAt) }}</td>
                <td>
                  <button :disabled="busy" @click="endSession(item)">
                    结束会话
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
      <section>
        <h2>最近安全活动</h2>
        <div class="table-wrap">
          <table>
            <thead>
              <tr>
                <th>活动</th>
                <th>时间</th>
                <th>浏览器</th>
                <th>结果</th>
                <th>邮件通知</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="event in events" :key="event.id">
                <td>{{ labels[event.event] || '账号安全活动' }}</td>
                <td>{{ dateText(event.occurredAt) }}</td>
                <td>
                  {{ event.browser === 'unknown' ? '未知' : event.browser }}
                </td>
                <td>
                  {{
                    event.result === 'success'
                      ? '成功'
                      : event.result === 'failed'
                        ? '未通过'
                        : '需留意'
                  }}
                </td>
                <td>
                  {{
                    event.mailState
                      ? mailLabels[event.mailState] || '请刷新核对'
                      : '—'
                  }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section></template
    >
  </div>
</template>
<style scoped>
.security-page {
  max-width: 960px;
}
.security-page section {
  padding: 1.5rem 0;
  border-top: 1px solid var(--line, #dce2e8);
}
.security-page h2 {
  font-size: 1.15rem;
}
.security-page form,
.actions {
  display: flex;
  flex-wrap: wrap;
  gap: 0.7rem;
  align-items: end;
}
.security-page label {
  min-width: 220px;
}
.security-page form:has(img) {
  display: block;
}
.security-page form:has(img) > * {
  margin-bottom: 1rem;
}
.key-list {
  list-style: none;
  padding: 0;
}
.key-list li {
  display: flex;
  flex-wrap: wrap;
  gap: 0.7rem;
  align-items: center;
  padding: 0.7rem 0;
}
.secret,
pre {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.notice {
  padding: 1rem;
  background: var(--surface-muted, #f3f5f7);
}
@media (max-width: 600px) {
  .security-page label {
    width: 100%;
  }
  .security-page button {
    min-height: 44px;
  }
  .table-wrap {
    overflow-x: auto;
  }
}
</style>
