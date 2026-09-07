import { z } from 'zod';
import { ThemeDigestSchema } from './themes.ts';
const revision = z.number().int().nonnegative();
export const ThemeSelectionInputSchema = z.object({ packageDigest: ThemeDigestSchema, baseRevision: revision }).strict();
export const ThemeConfigInputSchema = z.object({ baseRevision: revision, options: z.unknown() }).strict();
export const ThemeCopyConfigInputSchema = z.object({ fromDigest: ThemeDigestSchema, baseRevision: revision }).strict();
export const ThemeRestoreInputSchema = z.object({ releaseId: z.string().min(1).max(100), baseRevision: revision }).strict();
export const ThemePreviewInputSchema = z.object({
  packageDigest: ThemeDigestSchema,
  configRevision: revision,
  selectionRevision: revision,
  selections: z.array(z.object({ id: z.string().min(1).max(100), revision: z.number().int().positive() }).strict()).max(500).optional(),
}).strict();
export const ThemePublishInputSchema = z.object({ targets: z.array(z.string().min(1).max(100)).max(20).optional(), reason: z.string().trim().max(2000).default('') }).strict();
