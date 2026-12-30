import { fileAccept } from '@/hooks/useFileInput'

const ACTIVITY_REGEX = /\.(?:(?:fit|gpx|tcx)(?:\.gz)?|xml)$/i
const MEDIA_REGEX = /\.(jpe?g|png|gif|webp|avif|hei[cf]|jxl|tiff?|bmp|pdf)$/i
export const DESKTOP_UPLOAD_ACCEPT_ATTR =
  '.fit,.gpx,.tcx,.fit.gz,.gpx.gz,.tcx.gz,.xml,.jpg,.jpeg,.png,.gif,.webp,.avif,.heic,.heif,.jxl,.tif,.tiff,.bmp,.pdf'

export { isIOSPlatform } from '@/hooks/useFileInput'
export function getImportHubAcceptAttr(nav?: Parameters<typeof fileAccept>[1]) {
  return fileAccept(DESKTOP_UPLOAD_ACCEPT_ATTR, nav)
}

export function isActivityFile(f: File) {
  return ACTIVITY_REGEX.test(f.name)
}
export function isMediaFile(f: File) {
  return MEDIA_REGEX.test(f.name)
}
