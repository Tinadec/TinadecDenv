/**
 * Client-side avatar pre-compression helper.
 *
 * Ensures avatar files stay strictly within the 200 KiB server limit before upload:
 * - Files already <= maxBytes pass through untouched (preserving PNG alpha / GIF frames).
 * - Larger PNG/JPEG/WebP/GIF images are automatically downscaled & re-encoded via Canvas
 *   (512 -> 384 -> 256 -> 192 px, WebP/JPEG quality ladder) until <= 200 KiB.
 */

export const AVATAR_MAX_BYTES = 200 * 1024 // 200 KiB

const ALLOWED_AVATAR_MIMES = new Set([
  'image/png',
  'image/jpeg',
  'image/webp',
  'image/gif',
])

export interface PreparedAvatarResult {
  file: File
  compressed: boolean
  originalBytes: number
  finalBytes: number
}

export function formatKiB(bytes: number): string {
  return `${Math.max(1, Math.round(bytes / 1024))} KB`
}

function canvasToBlob(canvas: HTMLCanvasElement, mime: string, quality: number): Promise<Blob | null> {
  return new Promise((resolve) => {
    try {
      canvas.toBlob((blob) => resolve(blob), mime, quality)
    } catch {
      resolve(null)
    }
  })
}

async function decodeImageSource(file: File): Promise<{
  width: number
  height: number
  drawTo: (ctx: CanvasRenderingContext2D, w: number, h: number) => void
  dispose: () => void
}> {
  if (typeof createImageBitmap === 'function') {
    const bmp = await createImageBitmap(file)
    return {
      width: bmp.width,
      height: bmp.height,
      drawTo: (ctx, w, h) => ctx.drawImage(bmp, 0, 0, w, h),
      dispose: () => bmp.close(),
    }
  }
  const url = URL.createObjectURL(file)
  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const el = new Image()
      el.onload = () => resolve(el)
      el.onerror = () => reject(new Error('decode_failed'))
      el.src = url
    })
    return {
      width: img.naturalWidth || img.width,
      height: img.naturalHeight || img.height,
      drawTo: (ctx, w, h) => ctx.drawImage(img, 0, 0, w, h),
      dispose: () => URL.revokeObjectURL(url),
    }
  } catch (err) {
    URL.revokeObjectURL(url)
    throw err
  }
}

export async function prepareAvatarFileForUpload(
  file: File,
  options?: { maxBytes?: number; isZh?: boolean },
): Promise<PreparedAvatarResult> {
  const maxBytes = options?.maxBytes && options.maxBytes > 0 ? options.maxBytes : AVATAR_MAX_BYTES
  const isZh = options?.isZh ?? true
  const mime = (file.type || '').toLowerCase().trim()

  if (mime && !ALLOWED_AVATAR_MIMES.has(mime)) {
    throw new Error(
      isZh
        ? '仅支持 PNG、JPG、WebP 或 GIF 图片作为头像'
        : 'Only PNG, JPEG, WebP, or GIF images are supported for avatars',
    )
  }
  if (file.size === 0) {
    throw new Error(isZh ? '所选图片文件为空' : 'Selected image file is empty')
  }
  if (file.size <= maxBytes) {
    return {
      file,
      compressed: false,
      originalBytes: file.size,
      finalBytes: file.size,
    }
  }

  // Headless / non-DOM fallback (e.g. unit tests without canvas 2D context)
  if (typeof document === 'undefined') {
    throw new Error(
      isZh
        ? `头像不能超过 ${formatKiB(maxBytes)}（当前 ${formatKiB(file.size)}）`
        : `Avatar must be <= ${formatKiB(maxBytes)} (got ${formatKiB(file.size)})`,
    )
  }

  let source: Awaited<ReturnType<typeof decodeImageSource>>
  try {
    source = await decodeImageSource(file)
  } catch {
    throw new Error(
      isZh
        ? '无法解析该图片文件，请更换一张 PNG/JPG/WebP 图片'
        : 'Unable to decode image; please choose another PNG/JPEG/WebP image',
    )
  }

  try {
    const dims = [512, 384, 256, 192]
    const qualities = [0.86, 0.74, 0.62, 0.5, 0.38]
    const outputFormats: Array<{ mime: string; ext: string }> = [
      { mime: 'image/webp', ext: 'webp' },
      { mime: 'image/jpeg', ext: 'jpg' },
    ]

    const canvas = document.createElement('canvas')
    const ctx = canvas.getContext('2d')
    if (!ctx) {
      throw new Error(
        isZh
          ? `头像超过 ${formatKiB(maxBytes)}，请先压缩后再上传`
          : `Avatar exceeds ${formatKiB(maxBytes)}; please compress it before uploading`,
      )
    }

    const baseName = file.name.replace(/\.[^.]+$/, '') || 'avatar'
    for (const maxDim of dims) {
      const scale = Math.min(1, maxDim / Math.max(source.width, source.height, 1))
      const w = Math.max(1, Math.round(source.width * scale))
      const h = Math.max(1, Math.round(source.height * scale))
      canvas.width = w
      canvas.height = h
      ctx.clearRect(0, 0, w, h)
      source.drawTo(ctx, w, h)

      for (const fmt of outputFormats) {
        for (const q of qualities) {
          const blob = await canvasToBlob(canvas, fmt.mime, q)
          if (blob && blob.size > 0 && blob.size <= maxBytes) {
            const compressedFile = new File([blob], `${baseName}.${fmt.ext}`, {
              type: blob.type || fmt.mime,
              lastModified: Date.now(),
            })
            return {
              file: compressedFile,
              compressed: true,
              originalBytes: file.size,
              finalBytes: compressedFile.size,
            }
          }
        }
      }
    }

    throw new Error(
      isZh
        ? `自动压缩后仍超过 ${formatKiB(maxBytes)} 上限，请换一张更小的图片`
        : `Image still exceeds ${formatKiB(maxBytes)} even after compression; please pick a smaller image`,
    )
  } finally {
    source.dispose()
  }
}
