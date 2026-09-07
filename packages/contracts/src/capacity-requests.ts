import { z } from 'zod';

export const CapacityAcknowledgeInputSchema = z.object({
  operationId: z.uuid(),
  fingerprints: z.array(z.string().regex(/^[a-f0-9]{64}$/)).min(1).max(100),
}).strict();
