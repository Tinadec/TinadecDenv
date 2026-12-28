import { describe, expect, it } from 'vitest'
import { AVATAR_MAX_BYTES, prepareAvatarFileForUpload } from './avatarCompress'

describe('prepareAvatarFileForUpload', () => {
  it('passes through valid images <= 200 KiB untouched', async () => {
    const small = new File([new Uint8Array(64 * 1024)], 'icon.png', { type: 'image/png' })
    const res = await prepareAvatarFileForUpload(small, { isZh: true })
    expect(res.compressed).toBe(false)
    expect(res.file).toBe(small)
    expect(res.finalBytes).toBe(64 * 1024)
  })

  it('rejects unsupported MIME types like SVG', async () => {
    const svg = new File(['<svg></svg>'], 'evil.svg', { type: 'image/svg+xml' })
    await expect(prepareAvatarFileForUpload(svg, { isZh: false })).rejects.toThrow(/PNG, JPEG, WebP, or GIF/i)
  })

  it('rejects empty files', async () => {
    const empty = new File([], 'empty.png', { type: 'image/png' })
    await expect(prepareAvatarFileForUpload(empty, { isZh: true })).rejects.toThrow(/为空/)
  })

  it('enforces 200 KiB constant', () => {
    expect(AVATAR_MAX_BYTES).toBe(200 * 1024)
  })
})
