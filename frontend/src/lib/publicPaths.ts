const PUBLIC_PREFIXES = [
  '/login',
  '/register',
  '/forgot-password',
  '/reset-password',
  '/verify-email',
  '/callback',
  '/confirm-email-change',
  '/cancel-deletion',
]

export const LICENSES_PATH = '/licenses'

export function isLicensesPath(path: string) {
  return path === LICENSES_PATH || path === `${LICENSES_PATH}/`
}

export function isPublicPath(path: string) {
  return isLicensesPath(path) || PUBLIC_PREFIXES.some(prefix => path.startsWith(prefix))
}
