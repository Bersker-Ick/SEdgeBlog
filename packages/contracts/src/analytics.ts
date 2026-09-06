import { z } from 'zod';
export const AnalyticsSettingsSchema = z
  .object({
    enabled: z.boolean().default(false),
    estimateVisitors: z.boolean().default(false),
    recordSearchTerms: z.boolean().default(false),
    respectPrivacy: z.boolean().default(true),
    dailyBudget: z.number().int().min(100).max(1000000).default(100000),
  })
  .strict();
export type AnalyticsSettings = z.infer<typeof AnalyticsSettingsSchema>;
export type PublicAnalytics = {
  schemaVersion: 1;
  enabled: boolean;
  siteId: string;
  epoch: string;
  endpoint: string;
  allowedOrigins: string[];
  estimateVisitors: boolean;
  recordSearchTerms: boolean;
  respectPrivacy: boolean;
};
const base = {
  schemaVersion: z.literal(1),
  eventId: z.uuid(),
  pagePath: z
    .string()
    // A valid 400-character content path can exceed 500 bytes when URL encoded.
    .max(4000)
    .regex(/^\/(?!\/)[^?#]*$/),
  contentId: z.uuid().optional(),
  releaseId: z.uuid().optional(),
  occurredAt: z.iso.datetime(),
  sessionId: z.uuid().optional(),
  visitorToken: z.uuid().optional(),
  referrerHost: z
    .string()
    .max(253)
    .regex(/^[a-z0-9.-]+$/i)
    .optional(),
  campaign: z
    .object({
      source: z
        .string()
        .regex(/^[\p{L}\p{N}_ .-]{1,40}$/u)
        .optional(),
      medium: z
        .string()
        .regex(/^[\p{L}\p{N}_ .-]{1,40}$/u)
        .optional(),
      name: z
        .string()
        .regex(/^[\p{L}\p{N}_ .-]{1,60}$/u)
        .optional(),
    })
    .strict()
    .optional(),
};
export const AnalyticsEventSchema = z.discriminatedUnion('eventType', [
  z
    .object({
      ...base,
      eventType: z.literal('pageview'),
      properties: z.object({}).strict().default({}),
    })
    .strict(),
  z
    .object({
      ...base,
      eventType: z.literal('search'),
      properties: z
        .object({
          resultCount: z.number().int().min(0).max(100000),
          duration: z.enum(['fast', 'medium', 'slow']),
          term: z.string().max(80).optional(),
        })
        .strict(),
    })
    .strict(),
  z
    .object({
      ...base,
      eventType: z.enum(['subscription_view', 'subscription_submit']),
      properties: z.object({}).strict().default({}),
    })
    .strict(),
]);
export const AnalyticsBatchSchema = z
  .object({
    siteId: z.uuid(),
    epoch: z.uuid(),
    events: z.array(AnalyticsEventSchema).min(1).max(10),
  })
  .strict();
export type AnalyticsEvent = z.infer<typeof AnalyticsEventSchema>;
export const AnalyticsAttributionSchema = z
  .object({
    siteId: z.uuid(),
    epoch: z.uuid(),
    pagePath: base.pagePath,
    contentId: base.contentId,
    referrerHost: base.referrerHost,
  })
  .strict();
