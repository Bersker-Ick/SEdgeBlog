import { z } from 'zod';

export const PublicationSelectionInputSchema = z.object({
  selections: z.array(z.object({ id: z.string().min(1).max(100), revision: z.number().int().positive() })).max(500),
  targets: z.array(z.string()).optional(),
  reason: z.string().trim().max(2000).default(''),
});
export const PublicationReasonInputSchema = z.object({ reason: z.string().trim().max(2000).default('') });
