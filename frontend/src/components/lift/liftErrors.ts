import { ApiError } from '@/api/client'

export function apiErrorCode(err: unknown): string | undefined {
  if (err instanceof ApiError) {
    const code = err.json?.code ?? err.json?.error_code
    return typeof code === 'string' ? code : undefined
  }
  const code = (err as { code?: unknown } | null)?.code
  return typeof code === 'string' ? code : undefined
}

const ERROR_TEXT_KEYS: Record<string, string> = {
  ALREADY_REJECTED: 'lift.review.toasts.alreadyRejected',
  LIFT_DETECTION_OFF: 'lift.detectionHeader.masterOff',
  LIFT_MAP_DATA_MISSING: 'lift.review.toasts.mapDataMissing',
  LIFT_RECOMPUTE_RUNNING: 'lift.review.toasts.jobAlreadyRunning',
}

/** The text key for a refusal the user can understand, undefined for everything else. */
export function liftErrorKey(err: unknown): string | undefined {
  return ERROR_TEXT_KEYS[apiErrorCode(err) ?? '']
}

/** Another detection of this activity is running; the server changed nothing. */
export function isLiftRecomputeRunning(err: unknown): boolean {
  return apiErrorCode(err) === 'LIFT_RECOMPUTE_RUNNING'
}
