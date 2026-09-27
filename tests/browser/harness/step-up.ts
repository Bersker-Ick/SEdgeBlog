import { openDb } from '../../../apps/server/src/db.ts';
import { hash } from '../../../apps/server/src/auth.ts';
import { databasePath } from './instance.ts';
import type { BrowserContext } from './playwright-api.ts';

/**
 * Age the current browser session's step-up window so the real server refuses a
 * sensitive request.
 *
 * The server accepts a password login's own authentication as step-up
 * verification for five minutes (apps/server/src/security.ts requireStepUp), so
 * an owner who leaves the workbench open longer than that must be challenged
 * again. Waiting five real minutes would make the journey slow and
 * non-deterministic, so the stored timestamp is aged instead of the clock being
 * moved: same server decision, fixed input, no application code involved.
 */
export async function ageStepUp(
  context: BrowserContext,
  ageMs = 10 * 60 * 1000,
): Promise<{ agedSessions: number; agedAt: string }> {
  const cookies = await context.cookies();
  const tokens = cookies
    .filter((cookie) => cookie.name === 'sedge_session' && cookie.value)
    .map((cookie) => cookie.value);
  if (!tokens.length)
    throw new Error(
      'no session cookie in this browser context; sign in before ageing the step-up window',
    );
  const agedAt = new Date(Date.now() - ageMs).toISOString();
  const db = openDb(databasePath);
  try {
    let agedSessions = 0;
    for (const token of tokens) {
      agedSessions += db
        .prepare(
          'UPDATE session_security SET step_up_time=? WHERE token_hash=?',
        )
        .run(agedAt, hash(token)).changes;
    }
    if (!agedSessions)
      throw new Error(
        'the browser session has no security record; the fixture and the core disagree',
      );
    return { agedSessions, agedAt };
  } finally {
    db.close();
  }
}
