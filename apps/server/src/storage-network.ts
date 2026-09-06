import { lookup } from 'node:dns';
import { isIP, BlockList } from 'node:net';
import { Agent, request } from 'node:https';
import { isPublicAddress } from './extension-network.ts';
import { fail } from './errors.ts';
export function allowedStorageAddress(
  address: string,
  privateAllowed: boolean,
) {
  if (isPublicAddress(address)) return true;
  if (
    !privateAllowed ||
    address.startsWith('169.254.') ||
    address === '100.100.100.200' ||
    address.toLowerCase() === 'fd00:ec2::254' ||
    /^(?:fe[89ab]|::ffff:)/i.test(address)
  )
    return false;
  const allowed = new BlockList();
  for (const cidr of (process.env.SEDGE_STORAGE_PRIVATE_CIDRS || '')
    .split(',')
    .filter(Boolean)) {
    const [ip, bits] = cidr.trim().split('/'),
      family = isIP(ip);
    if (
      !family ||
      !bits ||
      !/^\d+$/.test(bits) ||
      Number(bits) < (family === 4 ? 8 : 32)
    )
      continue;
    try {
      allowed.addSubnet(ip, Number(bits), family === 4 ? 'ipv4' : 'ipv6');
    } catch {}
  }
  return (
    !!isIP(address) &&
    allowed.check(address, isIP(address) === 4 ? 'ipv4' : 'ipv6')
  );
}
export function validateStorageUrl(
  raw: string,
  privateAllowed = false,
  allowPath = false,
) {
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return fail(400, 'STORAGE_URL', '存储地址必须是有效 HTTPS 地址');
  }
  const host = url.hostname.replace(/^\[|\]$/g, '');
  if (
    url.protocol !== 'https:' ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    (!allowPath && url.pathname !== '/') ||
    (isIP(host) && !allowedStorageAddress(host, privateAllowed)) ||
    host.toLowerCase() === 'localhost' ||
    host.endsWith('.localhost')
  )
    fail(400, 'STORAGE_URL', '存储地址必须是允许访问的独立 HTTPS 来源');
  return url;
}
/** Every socket receives the validated DNS answer; no resolve-then-resolve-again window. */
export function storageLookup(privateAllowed = false): typeof lookup {
  return ((hostname: string, options: any, callback: any) => {
    lookup(hostname, { all: true, verbatim: true }, (error, addresses) => {
      if (
        error ||
        !addresses?.length ||
        addresses.some((x) => !allowedStorageAddress(x.address, privateAllowed))
      )
        return callback(new Error('存储地址解析不可用'));
      if (options?.all) callback(null, addresses);
      else callback(null, addresses[0].address, addresses[0].family);
    });
  }) as typeof lookup;
}
export function storageAgent(privateAllowed = false) {
  return new Agent({ keepAlive: true, lookup: storageLookup(privateAllowed) });
}
export async function deliveryRequest(
  raw: string,
  method: 'HEAD' | 'GET',
  headers: Record<string, string> = {},
) {
  const url = validateStorageUrl(raw, false, true);
  return await new Promise<{
    status: number;
    headers: Record<string, string | string[] | undefined>;
    bytes: number;
  }>((resolve, reject) => {
    const req = request(
      url,
      {
        method,
        agent: false,
        lookup: storageLookup(),
        headers: { 'accept-encoding': 'identity', ...headers },
      },
      (res) => {
        let bytes = 0;
        res.on('data', (data: Buffer) => {
          bytes += data.length;
          if (bytes > 1024) res.destroy(new Error('交付检查响应过大'));
        });
        res.on('end', () =>
          resolve({ status: res.statusCode || 0, headers: res.headers, bytes }),
        );
        res.on('error', () => reject(new Error('媒体交付检查未完成')));
      },
    );
    req.setTimeout(10000, () => req.destroy(new Error('媒体交付检查超时')));
    req.on('error', () => reject(new Error('媒体交付检查未完成')));
    req.end();
  });
}
