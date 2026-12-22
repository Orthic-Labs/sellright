/** The program behind admincatalog.ExecCodec: reads one image from standard input and writes {"width","height"} and a line feed
 *  before the WebP bytes, or {"status","message"} when it refuses the image. It holds the rules of the TypeScript engine's
 *  lib/asset-image.ts and uses the same library, so both engines store the same bytes.
 *    node image-codec.mjs <a package.json from which sharp resolves> */
import { createRequire } from 'node:module';

const sharp = createRequire(process.argv[2])('sharp');
const MAX_PIXELS = 64_000_000, MAX_EDGE = 16_383;
const end = (head, data) => { process.stdout.write(JSON.stringify(head) + '\n'); if (data) process.stdout.write(data); };
const refuse = (status, message) => end({ status, message });

const chunks = [];
for await (const c of process.stdin) chunks.push(c);
try {
  const image = sharp(Buffer.concat(chunks), { limitInputPixels: MAX_PIXELS, failOn: 'warning', pages: 1 }), meta = await image.metadata();
  const format = meta.format === 'heif' && meta.compression === 'av1' ? 'avif' : (meta.format ?? '').toLowerCase(), { width, height } = meta;
  if (!['jpeg', 'png', 'webp', 'avif', 'gif'].includes(format)) refuse(415, 'unsupported image format');
  else if (!(width >= 1 && height >= 1)) refuse(415, 'invalid image dimensions');
  else if (width > MAX_EDGE || height > MAX_EDGE || width * height > MAX_PIXELS) refuse(413, `image must be at most ${MAX_EDGE}px per edge and ${MAX_PIXELS} decoded pixels`);
  else end({ width, height }, await image.webp({ quality: 85 }).toBuffer());
} catch (e) {
  if (String(e?.message).includes('Input image exceeds pixel limit')) refuse(413, `image exceeds ${MAX_PIXELS} decoded pixels`);
  else refuse(415, 'unsupported format — could not decode image');
}
