import { z } from 'zod';
export const CommentModerationInputSchema = z.object({ status: z.enum(['pending', 'approved', 'hidden']) });
export const AdminCommentReplyInputSchema = z.object({ body: z.string().trim().min(1).max(5000), operationId: z.string().uuid().optional() });
