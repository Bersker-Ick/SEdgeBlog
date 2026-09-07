import { z } from 'zod';

export const OperationsSettingsSchema = z
  .object({
    enabled: z.boolean().default(false),
    intervalHours: z.number().int().min(1).max(168).default(24),
    retainCount: z.number().int().min(1).max(90).default(7),
    remoteEnabled: z.boolean().default(false),
    diskMinimumBytes: z
      .number()
      .int()
      .min(0)
      .max(1024 ** 5)
      .default(1024 ** 3),
    diskMinimumPercent: z.number().min(1).max(50).default(10),
  })
  .strict();
export type OperationsSettings = z.infer<typeof OperationsSettingsSchema>;
export const SchedulePublishInputSchema = z
  .object({
    operationId: z.uuid(),
    reason: z.string().trim().max(2000).default(''),
    contentId: z.uuid(),
    revision: z.number().int().positive(),
    scheduledAt: z.iso.datetime(),
    targets: z.array(z.string().min(1).max(100)).max(20).optional(),
  })
  .strict();
export type SchedulePublishInput = z.infer<typeof SchedulePublishInputSchema>;
export interface PublishSchedule {
  id: string;
  revision: number;
  contentId: string;
  contentRevision: number;
  title: string;
  scheduledAt: string;
  targets: string[];
  state: 'scheduled' | 'queued' | 'cancelled' | 'failed';
  createdAt: string;
  error: string | null;
  releaseId: string | null;
}
export interface OperationsBackupRun {
  id: string;
  trigger: 'manual' | 'scheduled';
  state:
    | 'queued'
    | 'running'
    | 'uploading'
    | 'checking'
    | 'succeeded'
    | 'failed'
    | 'unknown';
  createdAt: string;
  startedAt: string | null;
  finishedAt: string | null;
  backupId: string | null;
  size: number | null;
  sha256: string | null;
  remoteRequired: boolean;
  remoteVerified: boolean;
  localAvailable: boolean;
  attempts: number;
  error: string | null;
}
export interface OperationsAlert {
  id: string;
  kind: 'disk' | 'backup' | 'task';
  severity: 'warning' | 'critical';
  state: 'open' | 'acknowledged' | 'resolved';
  title: string;
  message: string;
  firstSeenAt: string;
  lastSeenAt: string;
  acknowledgedAt: string | null;
  resolvedAt: string | null;
  occurrences: number;
  actionPath: string;
  actionLabel: string;
}
export interface OperationsState {
  settings: OperationsSettings;
  revision: number;
  nextBackupAt: string | null;
  remoteConfigured: boolean;
  remoteError: string | null;
  availableTargets: string[];
  disk: {
    totalBytes: number;
    availableBytes: number;
    measuredAt: string;
  } | null;
  backups: OperationsBackupRun[];
  alerts: OperationsAlert[];
}

export const ReschedulePublishInputSchema = z.object({ operationId: z.uuid(), baseRevision: z.number().int().positive(), scheduledAt: z.iso.datetime(), reason: z.string().trim().max(2000).default('') }).strict();
export const OperationsUpdateInputSchema = z.object({ baseRevision: z.number().int().positive(), settings: OperationsSettingsSchema }).strict();
export const BackupOperationInputSchema = z.object({ operationId: z.uuid() }).strict();
export const ScheduleCancelInputSchema = z.object({ baseRevision: z.number().int().positive() }).strict();
