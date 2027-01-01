import { ApiError } from '@/api/client'

/** Whether the server refused to store a credential because it has no ENCRYPTION_KEY. */
export function isEncryptionMissing(error: unknown): boolean {
  return error instanceof ApiError && error.json?.code === 'encryption_not_configured'
}
