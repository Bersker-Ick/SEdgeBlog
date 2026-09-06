import { z } from 'zod';
import { ContentInputSchema } from './index.ts';
export const WritingSaveSchema = z
  .object({
    operationId: z.string().uuid(),
    contentId: z.string().uuid().optional(),
    templateId: z.string().min(1).max(100).optional(),
    templateRevision: z.number().int().positive().optional(),
    content: z.lazy(() => ContentInputSchema),
  })
  .strict();
const selections = z
  .array(
    z
      .object({ id: z.string().uuid(), revision: z.number().int().positive() })
      .strict(),
  )
  .min(1)
  .max(100)
  .refine(
    (xs) => new Set(xs.map((x) => x.id)).size === xs.length,
    '不能重复选择内容',
  );
export const WritingBatchSchema = z.discriminatedUnion('action', [
  z
    .object({
      operationId: z.string().uuid(),
      action: z.literal('update'),
      selections,
      patch: z
        .object({
          tags: z.array(z.string().min(1).max(60)).max(30).optional(),
          categories: z.array(z.string().min(1).max(60)).max(10).optional(),
          commentEnabled: z.boolean().optional(),
          pinned: z.boolean().optional(),
          group: z.string().trim().min(1).max(80).optional(),
        })
        .strict()
        .refine((x) => Object.keys(x).length > 0, '请选择修改项'),
    })
    .strict(),
  z
    .object({
      operationId: z.string().uuid(),
      action: z.literal('publish'),
      reason: z.string().trim().max(2000).default(''),
      selections,
      targets: z.array(z.string()).optional(),
    })
    .strict(),
]);
export type WritingSave = z.infer<typeof WritingSaveSchema>;
export type WritingBatch = z.infer<typeof WritingBatchSchema>;
