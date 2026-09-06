import { bundle } from '../lib/content';
export function GET() {
  return new Response(
    JSON.stringify({
      releaseId: bundle.releaseId,
      preview: bundle.preview === true,
    }),
    {
      headers: {
        'Content-Type': 'application/json',
        'Cache-Control': 'no-store',
      },
    },
  );
}
