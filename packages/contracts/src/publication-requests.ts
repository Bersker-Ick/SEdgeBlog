import { z } from 'zod';

// A publish request carries the caller's own operation identity so a lost
// response can be resolved from a durable receipt instead of a second release.
export const PublicationSelectionInputSchema = z.object({
  operationId: z.string().uuid(),
  selections: z
    .array(
      z.object({
        id: z.string().min(1).max(100),
        revision: z.number().int().positive(),
      }),
    )
    .max(500),
  targets: z.array(z.string()).optional(),
  reason: z.string().trim().max(2000).default(''),
});
export const PublicationOperationInputSchema = z.object({
  operationId: z.string().uuid(),
});
export const PublicationOperationSchema = z.object({
  operationId: z.string().uuid(),
  releaseId: z.string().min(1).max(100),
  generation: z.number().int().positive(),
  resolved: z.literal(true),
});
export const PublicationReasonInputSchema = z.object({
  reason: z.string().trim().max(2000).default(''),
});
