import { spawn, fork } from 'node:child_process';
import { readFile, stat, access, lstat, readdir } from 'node:fs/promises';
import { constants } from 'node:fs';
import { resolve, basename } from 'node:path';
import { fileURLToPath } from 'node:url';
import { fileTypeFromFile } from 'file-type';
import sharp from 'sharp';
import {
  ASSET_LIMITS,
  ImageRecipeSchema,
  type ImageRecipe,
  type AssetKind,
} from '../../../packages/contracts/src/assets.ts';
import { fail } from './errors.ts';
export const assetProcessorVersion = () =>
  `sharp-${sharp.versions.sharp}-vips-${sharp.versions.vips}-recipe-1`;
export interface ProcessedImage {
  processorVersion: string;
  width: number;
  height: number;
  animated: boolean;
  peakRssKiB: number;
  files: {
    name: string;
    role: string;
    mime: string;
    width: number;
    height: number;
    size: number;
    sha256: string;
  }[];
}
export type ScanResult = {
  state: 'clean' | 'rejected' | 'unavailable';
  version: string;
  message: string;
  peakRssKiB?: number;
};
function terminate(child: ReturnType<typeof spawn>) {
  try {
    if (child.pid) process.kill(-child.pid, 'SIGKILL');
  } catch {
    child.kill('SIGKILL');
  }
}
async function residentKiB(pid: number) {
  if (process.platform === 'linux') {
    try {
      const value = await readFile(`/proc/${pid}/status`, 'utf8');
      return Number(/^VmRSS:\s+(\d+)/m.exec(value)?.[1] || 0);
    } catch {
      return 0;
    }
  }
  return new Promise<number>((done) => {
    const p = spawn('/bin/ps', ['-o', 'rss=', '-p', String(pid)], {
      stdio: ['ignore', 'pipe', 'ignore'],
    });
    let value = '';
    p.stdout.on('data', (d) => (value += d));
    p.on('error', () => done(0));
    p.on('close', () => done(Number(value.trim()) || 0));
  });
}
export function runBounded(
  command: string,
  args: string[],
  options: {
    timeoutMs: number;
    memoryMiB: number;
    outputBytes?: number;
    env?: NodeJS.ProcessEnv;
  },
): Promise<{
  code: number | null;
  stdout: string;
  stderr: string;
  limited: boolean;
  peakRssKiB: number;
}> {
  return new Promise((done) => {
    const boundedArgs =
      process.platform === 'linux'
        ? [
            '--cpu=' + Math.ceil(options.timeoutMs / 1000),
            '--fsize=268435456',
            '--nofile=256',
            '--',
            command,
            ...args,
          ]
        : args;
    const child = spawn(
      process.platform === 'linux' ? '/usr/bin/prlimit' : command,
      boundedArgs,
      {
        detached: true,
        stdio: ['ignore', 'pipe', 'pipe'],
        env: options.env || { PATH: process.env.PATH, LANG: 'C', LC_ALL: 'C' },
      },
    );
    let stdout = '',
      stderr = '',
      total = 0,
      limited = false,
      finished = false,
      peakRssKiB = 0;
    const limit = options.outputBytes ?? 65536;
    const kill = () => {
      limited = true;
      terminate(child);
    };
    const timer = setTimeout(kill, options.timeoutMs);
    const monitor = setInterval(() => {
      if (child.pid)
        void residentKiB(child.pid).then((rss) => {
          peakRssKiB = Math.max(peakRssKiB, rss);
          if (!finished && rss > options.memoryMiB * 1024) kill();
        });
    }, 100);
    const finish = (code: number | null) => {
      if (finished) return;
      finished = true;
      clearTimeout(timer);
      clearInterval(monitor);
      done({ code, stdout, stderr, limited, peakRssKiB });
    };
    for (const [stream, name] of [
      [child.stdout, 'stdout'],
      [child.stderr, 'stderr'],
    ] as const)
      stream.on('data', (chunk) => {
        total += chunk.length;
        if (total > limit) {
          kill();
          return;
        }
        if (name === 'stdout') stdout += chunk.toString();
        else stderr += chunk.toString();
      });
    child.on('error', () => finish(null));
    child.on('close', (code) => finish(code));
  });
}
export async function processAssetImage(
  source: string,
  output: string,
  input: ImageRecipe,
): Promise<ProcessedImage> {
  const recipe = ImageRecipeSchema.parse(input);
  if (recipe.format === 'avif' && process.env.SEDGE_ASSET_AVIF !== '1')
    fail(409, 'AVIF_UNAVAILABLE', 'AVIF 尚未启用，请使用 WebP');
  return new Promise((accept, reject) => {
    const child = fork(
      fileURLToPath(new URL('./asset-image-child.ts', import.meta.url)),
      [],
      {
        detached: true,
        ...(process.platform === 'linux'
          ? { execPath: '/usr/bin/prlimit' }
          : {}),
        execArgv: [
          ...(process.platform === 'linux'
            ? [
                '--cpu=30',
                '--fsize=83886080',
                '--nofile=64',
                '--',
                process.execPath,
              ]
            : []),
          '--max-old-space-size=192',
          '--max-semi-space-size=16',
          '--import',
          'tsx',
        ],
        stdio: ['ignore', 'pipe', 'pipe', 'ipc'],
        env: {
          PATH: process.env.PATH,
          NODE_ENV: 'production',
          LANG: 'C',
          VIPS_CONCURRENCY: '1',
          MALLOC_ARENA_MAX: '2',
        },
      },
    );
    let finished = false,
      result: any,
      outputBytes = 0;
    const stop = (error?: Error) => {
      if (finished) return;
      finished = true;
      clearTimeout(timer);
      clearInterval(monitor);
      terminate(child);
      if (error) reject(error);
      else accept(result);
    };
    const timer = setTimeout(
      () => stop(Error('图片处理超时，请缩小图片或减少输出尺寸')),
      30000,
    );
    const monitor = setInterval(() => {
      if (child.pid)
        void residentKiB(child.pid).then((rss) => {
          if (!finished && rss > 512 * 1024)
            stop(Error('图片处理内存超过限制，请缩小图片后重试'));
        });
    }, 100);
    for (const stream of [child.stdout, child.stderr])
      stream?.on('data', (data) => {
        outputBytes += data.length;
        if (outputBytes > 65536) stop(Error('图片处理未完成，请检查文件'));
      });
    child.on('message', (message: any) => {
      if (message?.ok && message.peakRssKiB <= 512 * 1024) {
        result = message;
        stop();
      } else
        stop(Error(message?.error || '图片处理内存超过限制，请缩小图片后重试'));
    });
    child.on('error', () => stop(Error('图片处理组件不可用，请联系管理员')));
    child.on('close', () => {
      if (!finished) stop(Error('图片处理已中断，请重试'));
    });
    child.send({ source: resolve(source), output: resolve(output), recipe });
  });
}
const allowed: Record<
  string,
  { kind: AssetKind; extensions: string[]; canonical: string }
> = {
  'image/jpeg': {
    kind: 'image',
    extensions: ['jpg', 'jpeg'],
    canonical: 'image/jpeg',
  },
  'image/png': { kind: 'image', extensions: ['png'], canonical: 'image/png' },
  'image/gif': { kind: 'image', extensions: ['gif'], canonical: 'image/gif' },
  'image/webp': {
    kind: 'image',
    extensions: ['webp'],
    canonical: 'image/webp',
  },
  'audio/mpeg': { kind: 'audio', extensions: ['mp3'], canonical: 'audio/mpeg' },
  'audio/mp4': { kind: 'audio', extensions: ['m4a'], canonical: 'audio/mp4' },
  'audio/x-m4a': { kind: 'audio', extensions: ['m4a'], canonical: 'audio/mp4' },
  'audio/ogg': {
    kind: 'audio',
    extensions: ['ogg', 'oga', 'opus'],
    canonical: 'audio/ogg',
  },
  'video/mp4': { kind: 'video', extensions: ['mp4'], canonical: 'video/mp4' },
  'video/webm': {
    kind: 'video',
    extensions: ['webm'],
    canonical: 'video/webm',
  },
  'application/pdf': {
    kind: 'pdf',
    extensions: ['pdf'],
    canonical: 'application/pdf',
  },
};
export function declaredAssetType(name: string, mime: string, size: number) {
  const type = allowed[mime],
    extension = name.split('.').at(-1)?.toLowerCase();
  if (!type || !extension || !type.extensions.includes(extension))
    fail(
      400,
      'ASSET_TYPE',
      '文件名与类型不匹配，请选择 PNG、JPEG、GIF、WebP、MP3、M4A、OGG、MP4、WebM 或 PDF',
    );
  if (size <= 0 || size > ASSET_LIMITS[type.kind])
    fail(413, 'ASSET_SIZE', '文件超过该类型的大小限制');
  return { ...type, extension };
}
export async function validateAssetType(
  path: string,
  name: string,
  mime: string,
  size: number,
) {
  const type = declaredAssetType(name, mime, size),
    found = await fileTypeFromFile(path);
  const equivalent: Record<string, string> = {
    'audio/x-m4a': 'audio/mp4',
    'audio/opus': 'audio/ogg',
    'application/ogg': 'audio/ogg',
    'image/apng': 'image/png',
  };
  const detectedMime = found?.mime.split(';', 1)[0].trim();
  if (
    !detectedMime ||
    (equivalent[detectedMime] || detectedMime) !== type.canonical
  )
    fail(
      400,
      'ASSET_SIGNATURE',
      '文件内容与名称或声明类型不符，请重新导出文件',
    );
  const info = await lstat(path);
  if (!info.isFile() || info.isSymbolicLink() || info.size !== size)
    fail(400, 'ASSET_FILE', '上传文件不完整，请重新选择');
  return type;
}
export const assetProbeCommand = () =>
  process.env.SEDGE_ASSET_FFPROBE ||
  (process.platform === 'darwin'
    ? '/opt/homebrew/bin/ffprobe'
    : '/usr/bin/ffprobe');
export async function probeAsset(path: string, kind: AssetKind, mime: string) {
  if (kind === 'pdf' || kind === 'image')
    return { playable: false, width: null, height: null };
  const result = await runBounded(
    assetProbeCommand(),
    [
      '-v',
      'error',
      '-protocol_whitelist',
      'file',
      '-probesize',
      '5000000',
      '-analyzeduration',
      '5000000',
      '-show_entries',
      'format=format_name,duration:stream=codec_type,codec_name,width,height',
      '-of',
      'json',
      '-i',
      resolve(path),
    ],
    { timeoutMs: 15000, memoryMiB: 256 },
  );
  if (result.code !== 0 || result.limited)
    fail(
      409,
      'MEDIA_PROBE_UNAVAILABLE',
      '音视频检查未完成，请检查文件与媒体组件',
    );
  let data: any;
  try {
    data = JSON.parse(result.stdout);
  } catch {
    fail(409, 'MEDIA_PROBE_UNAVAILABLE', '音视频检查未完成，请重新导出文件');
  }
  const streams = Array.isArray(data.streams) ? data.streams : [],
    videos = streams.filter((s: any) => s.codec_type === 'video'),
    audios = streams.filter((s: any) => s.codec_type === 'audio');
  if (
    !streams.length ||
    Number(data.format?.duration) > 86400 ||
    videos.some(
      (s: any) => !s.width || !s.height || s.width > 16384 || s.height > 16384,
    )
  )
    fail(400, 'MEDIA_CONTAINER', '音视频容器无效或超出尺寸/时长上限');
  const playable =
    kind === 'audio'
      ? videos.length === 0 &&
        audios.length > 0 &&
        audios.every((s: any) =>
          ['mp3', 'aac', 'vorbis', 'opus'].includes(s.codec_name),
        )
      : videos.length > 0 &&
        videos.every((s: any) =>
          (mime === 'video/mp4' ? ['h264'] : ['vp8', 'vp9', 'av1']).includes(
            s.codec_name,
          ),
        ) &&
        audios.every((s: any) =>
          (mime === 'video/mp4' ? ['aac', 'mp3'] : ['opus', 'vorbis']).includes(
            s.codec_name,
          ),
        );
  return {
    playable,
    width: videos[0]?.width || null,
    height: videos[0]?.height || null,
  };
}
export async function assetCapabilities() {
  const executable = async (path: string) => {
    try {
      await access(path, constants.X_OK);
      return true;
    } catch {
      return false;
    }
  };
  const scanner = process.env.SEDGE_ASSET_CLAMSCAN,
    database = process.env.SEDGE_ASSET_SCAN_DATABASE;
  let scannerConfigured =
    !!scanner && !!database && (await executable(scanner));
  if (scannerConfigured) {
    try {
      scannerConfigured = (await stat(database!)).isDirectory();
      if (scannerConfigured) {
        const names = (await readdir(database!)).filter(
          (name) =>
            /^(?:main|daily)\.(?:cvd|cld)$/.test(name) ||
            /^[\w.-]+\.ndb$/.test(name),
        );
        scannerConfigured = false;
        for (const name of names) {
          const path = resolve(database!, name);
          try {
            const file = await lstat(path);
            await access(path, constants.R_OK);
            if (file.isFile() && !file.isSymbolicLink() && file.size > 0) {
              scannerConfigured = true;
              break;
            }
          } catch {}
        }
      }
    } catch {
      scannerConfigured = false;
    }
  }
  return {
    images: true,
    attachments: scannerConfigured,
    scannerConfigured,
    probeConfigured: await executable(assetProbeCommand()),
    avif: process.env.SEDGE_ASSET_AVIF === '1',
  };
}
export async function scanAsset(path: string): Promise<ScanResult> {
  const command = process.env.SEDGE_ASSET_CLAMSCAN,
    database = process.env.SEDGE_ASSET_SCAN_DATABASE;
  const unavailable = (version = '') => ({
    state: 'unavailable' as const,
    version,
    message: '附件检查暂不可用，请联系管理员配置扫描组件后重试',
  });
  if (
    !command ||
    !database ||
    !command.startsWith('/') ||
    basename(command) !== 'clamscan'
  )
    return unavailable();
  const version = await runBounded(command, ['--version'], {
    timeoutMs: 10000,
    memoryMiB: 512,
  });
  if (
    version.code !== 0 ||
    version.limited ||
    !/^ClamAV [\d.]+/.test(version.stdout)
  )
    return unavailable();
  const label = version.stdout.trim().slice(0, 200);
  const result = await runBounded(
    command,
    [
      '--database=' + resolve(database),
      '--no-summary',
      '--stdout',
      '--max-filesize=210M',
      '--max-scansize=256M',
      '--max-recursion=8',
      '--max-files=256',
      '--alert-exceeds-max=yes',
      '--follow-file-symlinks=0',
      '--follow-dir-symlinks=0',
      resolve(path),
    ],
    { timeoutMs: 60000, memoryMiB: 2048 },
  );
  if (result.limited || result.code === null || result.code > 1)
    return unavailable(label);
  if (result.code === 1)
    return {
      state: 'rejected',
      peakRssKiB: result.peakRssKiB,
      version: label,
      message: '附件未通过检查，请移除文件并使用可信来源重新导出',
    };
  if (!result.stdout.trim().endsWith(': OK')) return unavailable(label);
  return {
    state: 'clean',
    version: label,
    message: '',
    peakRssKiB: result.peakRssKiB,
  };
}
