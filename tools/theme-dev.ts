import { dev } from 'astro';
import { cp, mkdir, mkdtemp, symlink, writeFile, rm } from 'node:fs/promises';
import { watch } from 'node:fs';
import { resolve, join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { runtimeRoot } from '../packages/theme-tools/src/runtime.ts';
import {
  inspectThemeDirectory,
  ThemeError,
} from '../packages/theme-tools/src/index.ts';
import { developmentBundle } from './theme.ts';
import { executeSiteBuild } from '../packages/theme-tools/src/build.ts';

/** Explicitly trusted developer process. This is not the production sandbox. */
export async function developTheme(project: string, port: number) {
  const base = join(project, '.sedge');
  await mkdir(base, { recursive: true });
  const work = await mkdtemp(join(base, 'dev-')),
    site = join(work, 'apps/site'),
    bundlePath = join(work, 'bundle.json');
  let server: Awaited<ReturnType<typeof dev>> | undefined,
    watcher: ReturnType<typeof watch> | undefined,
    timer: NodeJS.Timeout | undefined;
  let stopping = false,
    restarting = false;
  try {
    await writeFile(join(work, 'package.json'), '{"type":"module"}');
    await symlink(
      join(runtimeRoot, 'node_modules'),
      join(work, 'node_modules'),
      'junction',
    );
    for (const path of [
      'apps/site',
      'packages/contracts',
      'packages/render',
      'packages/theme-sdk',
    ]) {
      await mkdir(resolve(work, path, '..'), { recursive: true });
      await cp(join(runtimeRoot, path), join(work, path), {
        recursive: true,
        filter: (source) =>
          !['node_modules', 'dist', '.astro', '.local'].includes(
            source.split('/').at(-1)!,
          ),
      });
    }
    Object.assign(process.env, {
      SEDGE_BUNDLE_PATH: bundlePath,
      SEDGE_THEME_DIR: project,
      SEDGE_THEME_WORK_DIR: join(work, 'cache'),
      SEDGE_OUTPUT_DIR: join(work, 'output'),
      ASTRO_TELEMETRY_DISABLED: '1',
    });
    const start = async () => {
      const theme = inspectThemeDirectory(project),
        bundle = await developmentBundle(project, theme, port);
      await writeFile(bundlePath, JSON.stringify(bundle), { mode: 0o600 });
      // Astro's dev server does not build Pagefind. Generate the same index once per content/config revision.
      const searchWork = join(work, 'search-build');
      try {
        const built = await executeSiteBuild(
          bundle,
          theme.directory,
          searchWork,
        );
        await rm(join(site, 'public/pagefind'), {
          recursive: true,
          force: true,
        });
        await cp(
          join(built.directory, 'pagefind'),
          join(site, 'public/pagefind'),
          { recursive: true },
        );
      } finally {
        await rm(searchWork, { recursive: true, force: true });
      }
      const { default: config } = await import(
        pathToFileURL(join(site, 'astro.config.mjs')).href +
          `?revision=${Date.now()}`
      );
      server = await dev({
        ...config,
        root: site,
        configFile: false,
        server: { host: '127.0.0.1', port },
        cacheDir: join(work, 'cache'),
        vite: { ...config.vite, cacheDir: join(work, 'vite-cache') },
      });
    };
    await start();
    console.log(
      `主题开发站：http://127.0.0.1:${port}\n页面入口：/hello-theme · /about · /archives · /tags · /search · /ly\n模板由 Astro 自动更新；theme-options.json、theme-content.json 或 theme.json 保存后自动重载。`,
    );
    watcher = watch(project, (event, name) => {
      if (
        !name ||
        !['theme-options.json', 'theme-content.json', 'theme.json'].includes(
          String(name),
        )
      )
        return;
      clearTimeout(timer);
      timer = setTimeout(async () => {
        if (stopping || restarting) return;
        restarting = true;
        try {
          await server?.stop();
          await start();
        } catch (error) {
          console.error(
            error instanceof ThemeError
              ? error.message
              : '开发配置暂不可读取，请修正并再次保存。',
          );
        } finally {
          restarting = false;
        }
      }, 250);
    });
    await new Promise<void>((accept) => {
      const stop = () => {
        stopping = true;
        process.off('SIGINT', stop);
        process.off('SIGTERM', stop);
        accept();
      };
      process.on('SIGINT', stop);
      process.on('SIGTERM', stop);
    });
  } finally {
    stopping = true;
    clearTimeout(timer);
    watcher?.close();
    await server?.stop();
    await rm(work, { recursive: true, force: true });
  }
}
