import { z } from 'zod';
import { ContentFeaturesSchema, ContentKindSchema } from './extensions.ts';
import { MediaUrlSchema } from './storage.ts';
const templateMetadata = z
  .object({
    title: z.string().max(240).optional(),
    excerpt: z.string().max(1000).optional(),
    tags: z.array(z.string().trim().min(1).max(60)).max(30).optional(),
    categories: z.array(z.string().trim().min(1).max(60)).max(10).optional(),
    cover: MediaUrlSchema.or(z.literal('')).optional(),
    commentEnabled: z.boolean().optional(),
    license: z.string().max(200).optional(),
    features: ContentFeaturesSchema.optional(),
  })
  .strict();
export const WritingTemplateInputSchema = z
  .object({
    name: z.string().trim().min(1).max(120),
    description: z.string().max(600).default(''),
    kind: ContentKindSchema.default('post'),
    format: z.enum(['markdown', 'html']).default('markdown'),
    body: z.string().max(2_000_000),
    defaultMetadata: templateMetadata.default({}),
    shared: z.boolean().default(false),
  })
  .strict();
export const WritingTemplateCreateSchema = WritingTemplateInputSchema.extend({
  operationId: z.string().uuid().optional(),
});
export const WritingTemplateUpdateSchema = WritingTemplateInputSchema.extend({
  baseRevision: z.number().int().positive(),
});
export const WritingTemplateDeleteSchema = z
  .object({ baseRevision: z.number().int().positive() })
  .strict();
export const WritingTemplateUseSchema = z
  .object({
    templateId: z.string().min(1).max(100),
    templateRevision: z.number().int().positive(),
  })
  .strict();
export type WritingTemplateInput = z.infer<typeof WritingTemplateInputSchema>;
export type WritingTemplate = WritingTemplateInput & {
  id: string;
  revision: number;
  builtin: boolean;
  editable: boolean;
  createdAt?: string;
  updatedAt?: string;
};
export interface WritingTemplateSnapshot {
  templateId: string;
  templateRevision: number;
  kind: WritingTemplateInput['kind'];
  format: 'markdown' | 'html';
  body: string;
  defaultMetadata: WritingTemplateInput['defaultMetadata'];
}
export interface EditorDocument {
  body: string;
  format: 'markdown' | 'html';
}
export interface EditorInsertion {
  from: number;
  to: number;
  id?: string;
  mode?: 'source' | 'visual';
  valid?: boolean;
  documentVersion?: number;
  blockId?: string;
}
export interface EditorPreflightIssue {
  code: string;
  message: string;
  from?: number;
  to?: number;
}
export interface EditorPreflight {
  editable: boolean;
  sourceBlocks: number;
  issues: EditorPreflightIssue[];
}
