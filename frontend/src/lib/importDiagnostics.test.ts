import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import { i18n } from '@/i18n/i18n'
import { importReasonLabel, importRequestReason, isImportUploadBusy } from './importDiagnostics'

describe('uploaded export retry diagnostics', () => {
  it('distinguishes a busy upload from one requiring reupload', async () => {
    await i18n.changeLanguage('en')
    const busy = new ApiError(409, '', { code: 'import_upload_busy', detail: 'file access failed' })
    const expired = new ApiError(409, '', { code: 'import_upload_unavailable' })
    expect(isImportUploadBusy(busy)).toBe(true)
    expect(isImportUploadBusy(expired)).toBe(false)
    expect(importRequestReason(busy)).toBe('upload busy')
    expect(importRequestReason(expired)).toBe('upload unavailable')
    expect(importReasonLabel(importRequestReason(busy), i18n.t.bind(i18n))).toBe(
      'This upload is currently in use. Try again shortly without uploading it again.',
    )
    expect(importReasonLabel(importRequestReason(expired), i18n.t.bind(i18n))).toBe(
      'Upload no longer available. Upload the export again.',
    )
  })

  it.each([
    new ApiError(409, '', { detail: 'upload busy' }),
    new ApiError(500, '', { code: 'import_upload_busy' }),
    new Error('upload busy'),
  ])('does not offer retry without the stable conflict code', error => {
    expect(isImportUploadBusy(error)).toBe(false)
  })
})

it('says that an upload stalled', async () => {
  await i18n.changeLanguage('en')
  const stalled = new ApiError(400, '', { code: 'upload_stalled', detail: 'The upload stopped or was too slow.' })
  expect(importReasonLabel(importRequestReason(stalled), i18n.t.bind(i18n))).toBe(
    'Upload interrupted or too slow. Check your connection and try again.',
  )
})
