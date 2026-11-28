import type {
  BuilderClaimResponse,
  BuilderDeviceStatus,
  BuilderHeartbeatResponse,
  BuilderPairResponse,
  BuilderTask,
} from '../../../packages/contracts/src/builder.ts';

export class BuilderError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message);
    this.name = 'BuilderError';
  }
}

export interface BuilderIdentity {
  commit: string;
  nodeVersion: string;
  platform: string;
  arch: string;
  runtimeDigest: string;
  sourceManifestSha256: string;
}

/** Thin client for /api/builder/v1; it never touches admin routes. */
export class BuilderApi {
  constructor(
    readonly server: string,
    private token?: string,
  ) {}

  private url(path: string): string {
    return `${this.server.replace(/\/+$/, '')}${path}`;
  }

  private headers(json: boolean, token = this.token): Record<string, string> {
    const headers: Record<string, string> = {};
    if (token) headers.Authorization = `Bearer ${token}`;
    if (json) headers['Content-Type'] = 'application/json';
    return headers;
  }

  private async send(
    path: string,
    init: RequestInit,
    token = this.token,
  ): Promise<Response> {
    const response = await fetch(this.url(path), {
      ...init,
      headers: { ...this.headers(!(init.body instanceof Uint8Array), token), ...(init.headers ?? {}) },
      signal: AbortSignal.timeout(90_000),
    });
    if (response.ok || response.status === 204) return response;
    let code = 'HTTP_' + response.status;
    let message = response.statusText;
    try {
      const body = (await response.json()) as {
        error?: { code?: string; message?: string };
      };
      code = body.error?.code ?? code;
      message = body.error?.message ?? message;
    } catch {}
    throw new BuilderError(response.status, code, message);
  }

  async pair(code: string, name: string): Promise<BuilderPairResponse> {
    const response = await this.send('/api/builder/v1/pair', {
      method: 'POST',
      body: JSON.stringify({ code, name, ...identity() }),
    }, '');
    const body = (await response.json()) as { data: BuilderPairResponse };
    return body.data;
  }

  async heartbeat(input: {
    commit: string;
    runtimeDigest: string;
    busy: boolean;
  }): Promise<BuilderHeartbeatResponse> {
    const response = await this.send('/api/builder/v1/heartbeat', {
      method: 'POST',
      body: JSON.stringify(input),
    });
    return ((await response.json()) as { data: BuilderHeartbeatResponse }).data;
  }

  async claim(waitSeconds: number): Promise<BuilderTask | null> {
    const response = await this.send('/api/builder/v1/tasks/claim', {
      method: 'POST',
      body: JSON.stringify({ waitSeconds }),
    });
    if (response.status === 204) return null;
    return ((await response.json()) as { data: BuilderClaimResponse }).data.task;
  }

  async input(taskId: string, name: 'bundle.json' | 'theme.zip'): Promise<{ bytes: Uint8Array; declared: string }> {
    const response = await this.send(`/api/builder/v1/tasks/${taskId}/input/${name}`, {
      method: 'GET',
    });
    return {
      declared: response.headers.get('x-content-sha256') ?? '',
      bytes: new Uint8Array(await response.arrayBuffer()),
    };
  }

  async upload(taskId: string, zip: Uint8Array, digest: string): Promise<void> {
    await this.send(`/api/builder/v1/tasks/${taskId}/result`, {
      method: 'POST',
      body: zip as unknown as BodyInit,
      headers: { 'X-Content-SHA256': digest, 'Content-Type': 'application/octet-stream' },
    });
  }

  async fail(taskId: string, code: string, message: string, log: string): Promise<string> {
    const response = await this.send(`/api/builder/v1/tasks/${taskId}/fail`, {
      method: 'POST',
      body: JSON.stringify({ code, message, log: log.slice(0, 1_000_000) }),
    });
    return ((await response.json()) as { data: { state: string } }).data.state;
  }

  async extend(taskId: string): Promise<string> {
    const response = await this.send(`/api/builder/v1/tasks/${taskId}/extend`, {
      method: 'POST',
      body: '{}',
    });
    return ((await response.json()) as { data: { leaseExpiresAt: string } }).data
      .leaseExpiresAt;
  }

  async status(): Promise<{ state: BuilderDeviceStatus; pendingTasks: number }> {
    const beat = await this.heartbeat({
      commit: identity().commit,
      runtimeDigest: identity().runtimeDigest,
      busy: false,
    });
    return { state: beat.state, pendingTasks: beat.pendingTasks };
  }
}

let cachedIdentity: BuilderIdentity | undefined;

/** Identity is computed lazily: runtimeDigest hashes the repository source. */
export function setIdentity(value: BuilderIdentity): void {
  cachedIdentity = value;
}

export function identity(): BuilderIdentity {
  if (!cachedIdentity) throw new Error('IDENTITY_NOT_COMPUTED');
  return cachedIdentity;
}
