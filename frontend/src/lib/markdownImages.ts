// Images in rendered Markdown (e.g. chat answers) load without a click, so
// only sources from Skadia itself are loaded automatically: http(s) URLs of
// the page's own origin. Every other image is shown as a link the user can
// open deliberately. (react-markdown's URL check already empties data: and
// blob: sources before they get here; they are rejected here as well.)

/** True when an image with this `src` may be loaded without user action. */
export function isAutoLoadableImageSrc(src: string, pageOrigin: string = window.location.origin): boolean {
  const trimmed = src.trim()
  if (trimmed === '') return false
  let url: URL
  try {
    url = new URL(trimmed, pageOrigin)
  } catch {
    return false
  }
  return (url.protocol === 'http:' || url.protocol === 'https:') && url.origin === pageOrigin
}

/** The `src` as an openable http(s) link target, or null when it is none. */
export function imageLinkHref(src: string, pageOrigin: string = window.location.origin): string | null {
  try {
    const url = new URL(src.trim(), pageOrigin)
    return url.protocol === 'http:' || url.protocol === 'https:' ? url.href : null
  } catch {
    return null
  }
}
