// This entry point only receives server-owned paths over IPC; no public route
// accepts image processor commands or arbitrary filesystem paths.
import sharp, { type Sharp } from 'sharp';
import { createHash } from 'node:crypto';
import { lstat, mkdir, readFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import {
  ImageRecipeSchema,
  ASSET_LIMITS,
} from '../../../packages/contracts/src/assets.ts';
sharp.cache({ memory: 24, files: 0, items: 0 });
sharp.concurrency(1);
const processorVersion = `sharp-${sharp.versions.sharp}-vips-${sharp.versions.vips}-recipe-1`;
process.once('message', async (message: any) => {
  try {
    const source = resolve(message.source),
      output = resolve(message.output),
      recipe = ImageRecipeSchema.parse(message.recipe);
    const entry = await lstat(source);
    if (
      !entry.isFile() ||
      entry.isSymbolicLink() ||
      entry.size > ASSET_LIMITS.image
    )
      throw Error('图片原件不可用或超过大小限制');
    await mkdir(output, { recursive: true, mode: 0o700 });
    const metadata = await sharp(source, {
      animated: true,
      limitInputPixels: ASSET_LIMITS.pixels,
      failOn: 'error',
    }).metadata();
    const width = metadata.autoOrient?.width || metadata.width || 0,
      height =
        metadata.autoOrient?.height ||
        metadata.pageHeight ||
        metadata.height ||
        0,
      pages = metadata.pages || 1;
    const frameHeight = metadata.pageHeight || height;
    if (
      !width ||
      !height ||
      width > ASSET_LIMITS.dimension ||
      frameHeight > ASSET_LIMITS.dimension ||
      width * frameHeight * pages > ASSET_LIMITS.pixels ||
      pages > 500
    )
      throw Error('图片尺寸或动画帧数超过处理上限');
    const animated = pages > 1;
    if (!['jpeg', 'png', 'webp', 'gif'].includes(metadata.format || ''))
      throw Error('图片格式暂不支持');
    if (animated && !['gif', 'webp'].includes(metadata.format || ''))
      throw Error('此动图格式暂不支持，请另存为 GIF 或 WebP');
    if (animated && (recipe.rotation !== 0 || recipe.crop))
      throw Error('动图暂不支持裁剪或旋转，可上传编辑后的文件');
    const rotatedWidth = recipe.rotation % 180 ? frameHeight : width,
      rotatedHeight = recipe.rotation % 180 ? width : frameHeight;
    if (
      recipe.crop &&
      (recipe.crop.left + recipe.crop.width > rotatedWidth ||
        recipe.crop.top + recipe.crop.height > rotatedHeight)
    )
      throw Error('裁剪区域超出了旋转后的图片范围');
    const actualWidth = recipe.crop?.width || rotatedWidth,
      actualHeight = recipe.crop?.height || rotatedHeight;
    const files: any[] = [];
    let total = 0;
    async function save(
      pipeline: Sharp,
      name: string,
      role: string,
      mime: string,
    ) {
      const path = join(output, name),
        info = await pipeline.toFile(path),
        bytes = await readFile(path);
      total += bytes.length;
      if (total > ASSET_LIMITS.outputBytes)
        throw Error('处理后的图片总大小超过上限，请缩小尺寸后重试');
      files.push({
        name,
        role,
        mime,
        width: info.width,
        height: info.pageHeight || info.height,
        size: bytes.length,
        sha256: createHash('sha256').update(bytes).digest('hex'),
      });
    }
    function base(animatedInput = false) {
      let p = sharp(source, {
        animated: animatedInput,
        limitInputPixels: ASSET_LIMITS.pixels,
        failOn: 'error',
      }).autoOrient();
      if (recipe.rotation) p = p.rotate(recipe.rotation);
      if (recipe.crop) p = p.extract(recipe.crop);
      return p.toColourspace('srgb');
    }
    if (animated) {
      const ext = metadata.format!;
      let p = base(true);
      p =
        ext === 'gif'
          ? p.gif({ effort: 4, loop: metadata.loop, delay: metadata.delay })
          : p.webp({
              quality: recipe.quality,
              loop: metadata.loop,
              delay: metadata.delay,
            });
      await save(p, `original.${ext}`, 'original', `image/${ext}`);
      await save(
        sharp(source, {
          page: 0,
          pages: 1,
          limitInputPixels: ASSET_LIMITS.pixels,
          failOn: 'error',
        })
          .autoOrient()
          .resize({ width: Math.min(480, width), withoutEnlargement: true })
          .toColourspace('srgb')
          .webp({ quality: recipe.quality }),
        'preview.webp',
        'preview',
        'image/webp',
      );
    } else {
      const ext = metadata.format === 'jpeg' ? 'jpg' : metadata.format!;
      let full = base();
      full =
        ext === 'jpg'
          ? full.jpeg({ quality: recipe.quality, mozjpeg: true })
          : ext === 'png'
            ? full.png({ compressionLevel: 9 })
            : ext === 'gif'
              ? full.gif({ effort: 4 })
              : full.webp({ quality: recipe.quality });
      await save(
        full,
        `original.${ext}`,
        'original',
        ext === 'jpg' ? 'image/jpeg' : `image/${ext}`,
      );
      for (const w of [
        ...new Set(recipe.widths.map((w) => Math.min(w, actualWidth))),
      ].sort((a, b) => a - b)) {
        let p = base().resize({ width: w, withoutEnlargement: true });
        p =
          recipe.format === 'avif'
            ? p.avif({ quality: recipe.quality, effort: 3 })
            : p.webp({ quality: recipe.quality, effort: 4 });
        await save(
          p,
          `${w}.${recipe.format}`,
          `responsive-${w}`,
          `image/${recipe.format}`,
        );
      }
    }
    process.send?.({
      ok: true,
      processorVersion,
      width: actualWidth,
      height: actualHeight,
      animated,
      files,
      peakRssKiB: process.resourceUsage().maxRSS,
    });
  } catch (e) {
    process.send?.({
      ok: false,
      error:
        e instanceof Error && /^[\u4e00-\u9fff]/.test(e.message)
          ? e.message
          : '图片无法解码，请检查文件或换用其他图片',
    });
  } finally {
    process.disconnect?.();
  }
});
