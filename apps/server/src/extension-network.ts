import { lookup } from 'node:dns/promises';
import { isIP, BlockList } from 'node:net';
import { request as httpRequest } from 'node:http';
import { request as httpsRequest } from 'node:https';
import { AppError } from './errors.ts';

const blocked4 = new BlockList();
for (const [address, prefix] of [
  ['0.0.0.0', 8],
  ['10.0.0.0', 8],
  ['100.64.0.0', 10],
  ['127.0.0.0', 8],
  ['169.254.0.0', 16],
  ['172.16.0.0', 12],
  ['192.0.0.0', 24],
  ['192.0.2.0', 24],
  ['192.168.0.0', 16],
  ['198.18.0.0', 15],
  ['198.51.100.0', 24],
  ['203.0.113.0', 24],
  ['224.0.0.0', 4],
  ['240.0.0.0', 4],
] as const)
  blocked4.addSubnet(address, prefix, 'ipv4');
const global6 = new BlockList();
global6.addSubnet('2000::', 3, 'ipv6');
const blocked6 = new BlockList();
for (const [address, prefix] of [
  ['2001::', 23],
  ['2001:db8::', 32],
  ['2002::', 16],
  ['3fff::', 20],
] as const)
  blocked6.addSubnet(address, prefix, 'ipv6');
export function isPublicAddress(address: string): boolean {
  const kind = isIP(address);
  return kind === 4
    ? !blocked4.check(address, 'ipv4')
    : kind === 6 &&
        global6.check(address, 'ipv6') &&
        !blocked6.check(address, 'ipv6');
}
export type PublicRequestOptions = {
  method?: 'GET' | 'POST';
  body?: string;
  headers?: Record<string, string>;
  maxBytes?: number;
  timeoutMs?: number;
  redirects?: number;
};
export type PublicResponse = {
  status: number;
  body: string;
  url: string;
  headers: Record<string, string | string[] | undefined>;
};
export type PublicRequester = (
  url: string,
  options?: PublicRequestOptions,
) => Promise<PublicResponse>;
const networkError = () =>
  new AppError(502, 'FETCH_FAILED', '远端请求未完成，请核对地址或稍后重试');
/** DNS is checked once per hop and that exact address is used by the socket. No environment bypass. */
export function createPublicRequester(
  dependencies: {
    lookup?: typeof lookup;
    httpRequest?: typeof httpRequest;
    httpsRequest?: typeof httpsRequest;
  } = {},
): PublicRequester {
  return async (input, options = {}) => {
    let url = new URL(input);
    const authenticated = Object.keys(options.headers || {}).some((name) =>
      ['authorization', 'proxy-authorization', 'cookie'].includes(
        name.toLowerCase(),
      ),
    );
    const started = Date.now();
    const timeout = Math.min(options.timeoutMs || 15000, 30000),
      maxBytes = Math.min(options.maxBytes || 2 * 1024 * 1024, 4 * 1024 * 1024);
    for (let hop = 0; hop <= Math.min(options.redirects ?? 3, 3); hop++) {
      if (authenticated && url.protocol !== 'https:')
        throw new AppError(
          400,
          'HTTPS_REQUIRED',
          '包含身份凭据的请求必须使用 HTTPS',
        );
      if (
        !['http:', 'https:'].includes(url.protocol) ||
        url.username ||
        url.password ||
        (url.port && !['80', '443'].includes(url.port))
      )
        throw new AppError(
          400,
          'UNSAFE_URL',
          '抓取地址必须使用公开 HTTP(S) 标准端口',
        );
      const dnsRemaining = timeout - (Date.now() - started);
      if (dnsRemaining <= 0) throw networkError();
      const hostname = url.hostname.replace(/^\[|\]$/g, '');
      let addresses: { address: string; family: number }[];
      try {
        addresses = isIP(hostname)
          ? [{ address: hostname, family: isIP(hostname) }]
          : await Promise.race([
              (dependencies.lookup || lookup)(hostname, {
                all: true,
                verbatim: true,
              }),
              new Promise<never>((_, reject) => {
                const timer = setTimeout(
                  () => reject(networkError()),
                  dnsRemaining,
                );
                timer.unref();
              }),
            ]);
      } catch {
        throw networkError();
      }
      if (
        !addresses.length ||
        addresses.some((a) => !isPublicAddress(a.address))
      )
        throw new AppError(400, 'UNSAFE_ADDRESS', '抓取地址不能指向内部网络');
      const pinned = addresses[0],
        remaining = timeout - (Date.now() - started);
      if (remaining <= 0) throw networkError();
      const response = await new Promise<PublicResponse>((resolve, reject) => {
        const request = (
          url.protocol === 'https:'
            ? dependencies.httpsRequest || httpsRequest
            : dependencies.httpRequest || httpRequest
        )(
          url,
          {
            method: options.method || 'GET',
            agent: false,
            headers: {
              'User-Agent': 'SEdgeBlog/1.0',
              'Accept-Encoding': 'identity',
              ...options.headers,
            },
            lookup: ((_name: string, opts: any, callback: any) =>
              opts?.all
                ? callback(null, [pinned])
                : callback(null, pinned.address, pinned.family)) as any,
          },
          (res) => {
            const chunks: Buffer[] = [];
            let length = 0;
            if (
              res.headers['content-encoding'] &&
              res.headers['content-encoding'] !== 'identity'
            ) {
              res.destroy();
              reject(networkError());
              return;
            }
            res.on('data', (chunk: Buffer) => {
              length += chunk.length;
              if (length > maxBytes) {
                res.destroy();
                reject(
                  new AppError(502, 'FETCH_TOO_LARGE', '远端内容超过大小限制'),
                );
              } else chunks.push(chunk);
            });
            res.on('end', () =>
              resolve({
                status: res.statusCode || 0,
                body: Buffer.concat(chunks).toString('utf8'),
                url: url.href,
                headers: res.headers,
              }),
            );
            res.on('error', () => reject(networkError()));
          },
        );
        const timer = setTimeout(
          () => request.destroy(networkError()),
          remaining,
        );
        timer.unref();
        request.on('close', () => clearTimeout(timer));
        request.on('error', () => reject(networkError()));
        request.end(options.body);
      });
      if (![301, 302, 303, 307, 308].includes(response.status)) return response;
      // Credentials never cross redirect boundaries; API writes are never replayed.
      if (
        authenticated ||
        options.method === 'POST' ||
        !response.headers.location ||
        hop === Math.min(options.redirects ?? 3, 3)
      )
        throw networkError();
      url = new URL(String(response.headers.location), url);
    }
    throw networkError();
  };
}
export const publicRequest = createPublicRequester();
