import { z } from 'zod';

// URLs also receive deployment-specific origin and host checks in the console.
// These models describe the same requests used by the embedded Go pages.
export const InstallationSettingsSchema = z.object({
  adminOrigin: z.string().min(1).max(2048),
  siteTitle: z.string().trim().min(1).max(100),
  siteUrl: z.string().max(2048).default(''),
  previewOrigin: z.string().max(2048).default(''),
  profile: z.enum(['compact', 'standard', 'balanced', 'throughput']),
}).strict();

export const InstallationUnlockSchema = z.object({
  token: z.string().min(32).max(256),
}).strict();

export const InstallationSetupSchema = z.object({
  username: z.string().trim().min(1).max(100),
  password: z.string().min(14).max(2048),
  settings: InstallationSettingsSchema,
}).strict();

export const InstallationUpdateSchema = z.object({
  baseRevision: z.string().regex(/^[a-f0-9]{64}$/),
  settings: InstallationSettingsSchema,
}).strict();

export const InstallationActionSchema = z.object({
  action: z.enum(['start', 'stop', 'restart', 'rollback']),
}).strict();

export type InstallationSettings = z.infer<typeof InstallationSettingsSchema>;
export type InstallationStatus = {
  installed: boolean;
  mode: 'setup' | 'ready' | 'maintenance';
  authenticated: boolean;
  csrfToken?: string;
  purpose?: 'setup' | 'recovery' | 'owner';
  username?: string;
  settings?: InstallationSettings;
  revision?: string;
  coreRunning?: boolean;
  processRunning?: boolean;
  authAvailable?: boolean;
  adminAvailable?: boolean;
  profileLocked?: boolean;
  checks?: { id: string; label: string; state: 'ok' | 'warning' | 'error'; message: string }[];
};
