import { ApiError } from '@/api/client'

export function apiErrorCode(err: unknown): string | undefined {
  if (err instanceof ApiError) {
    const code = err.json?.code ?? err.json?.error_code
    return typeof code === 'string' ? code : undefined
  }
  const code = (err as { code?: unknown } | null)?.code
  return typeof code === 'string' ? code : undefined
}

/** The settings of the user switch lift detection off, so nothing was discarded and nothing is detected. */
export function isLiftDetectionOff(err: unknown): boolean {
  return apiErrorCode(err) === 'LIFT_DETECTION_OFF'
}
