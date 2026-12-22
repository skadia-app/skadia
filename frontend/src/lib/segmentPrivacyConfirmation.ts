import { ApiError } from '@/api/client'

/** Publishing or sharing needs the owner's confirmation because of a privacy zone. */
export function isPublishPrivacyConfirmationError(error: unknown): boolean {
  if (!(error instanceof ApiError) || error.status !== 409) return false
  const title = typeof error.json?.title === 'string' ? error.json.title : ''
  const code = typeof error.json?.code === 'string' ? error.json.code : ''
  const detail = typeof error.json?.detail === 'string' ? error.json.detail : error.body
  return (
    code === 'segment_publish_privacy_confirmation_required' ||
    title === 'Privacy Confirmation Required' ||
    detail.includes('active privacy zone') ||
    detail.includes('Privacy-Zone')
  )
}
