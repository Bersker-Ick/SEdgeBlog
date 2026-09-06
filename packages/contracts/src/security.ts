export type SecuritySession = {
  username: string;
  csrfToken: string;
  accountId: string;
  role?: 'owner' | 'admin' | 'editor' | 'author';
  recoveryRequired?: boolean;
};
export type AuthChallenge = { challengeId: string; expiresAt: string };
export type PasswordLoginResult =
  SecuritySession | ({ next: 'totp' } & AuthChallenge);
export type SecurityPasskey = {
  id: string;
  name: string;
  deviceType: string;
  backedUp: number;
  createdAt: string;
  lastUsedAt: string | null;
};
export type SecurityOverview = {
  totpEnabled: boolean;
  keyAvailable: boolean;
  passkeys: SecurityPasskey[];
  recoveryRemaining: number;
  verifiedEmail: string | null;
  smtpConfigured: boolean;
  emailVerification?: {
    challengeId: string;
    expiresAt: string;
    state: string;
  } | null;
  recoveryRequired: boolean;
  strongFactor: boolean;
};
export type SecurityEvent = {
  id: string;
  event: string;
  occurredAt: string;
  network: string;
  browser: string;
  result: string;
  mailState?: string | null;
};
