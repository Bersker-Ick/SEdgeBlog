import { z } from 'zod';
export const ModerationSettingsSchema = z.object({
  enabled: z.boolean().default(true),
  blockedTerms: z.array(z.string().trim().min(1).max(100)).max(100).default([]),
  blockedEmails: z
    .array(z.string().trim().toLowerCase().email())
    .max(100)
    .default([]),
  maxLinks: z.number().int().min(0).max(50).default(3),
  duplicateWindowSeconds: z.number().int().min(0).max(86400).default(600),
  replyNotifications: z.boolean().default(false),
});
export type ModerationSettings = z.infer<typeof ModerationSettingsSchema>;
