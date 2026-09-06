import { mkdtemp, mkdir, rm, copyFile } from 'node:fs/promises';
import { constants } from 'node:fs';
import { join, resolve, dirname } from 'node:path';
import { tmpdir } from 'node:os';
import { pathToFileURL } from 'node:url';
import { create } from 'tar';
import { createThemeProject } from './create-theme.ts';
import { ThemeError } from '../packages/theme-tools/src/errors.ts';
export async function bootstrapTheme(output: string) {
  const destination = resolve(output),
    work = await mkdtemp(join(tmpdir(), 'sedge-theme-bootstrap-'));
  try {
    await createThemeProject(join(work, 'my-theme'));
    const archive = join(work, 'starter.tgz');
    await create(
      { cwd: work, file: archive, gzip: true, portable: true, noMtime: true },
      ['my-theme'],
    );
    await mkdir(dirname(destination), { recursive: true });
    await copyFile(archive, destination, constants.COPYFILE_EXCL);
    return destination;
  } finally {
    await rm(work, { recursive: true, force: true });
  }
}
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(resolve(process.argv[1])).href
)
  (process.argv[2]
    ? bootstrapTheme(process.argv[2])
    : Promise.reject(
        new ThemeError(
          'THEME_BOOTSTRAP_ARGUMENT',
          '用法：theme-bootstrap.ts <输出.tgz>',
        ),
      )
  )
    .then((path) =>
      console.log(
        `独立主题起步包：${path}\n解压后进入 my-theme，运行 npm install。无需保留原博客仓库。`,
      ),
    )
    .catch((error) => {
      console.error(
        error instanceof ThemeError
          ? error.message
          : '无法生成起步包；请确认目标文件不存在',
      );
      process.exitCode = 1;
    });
