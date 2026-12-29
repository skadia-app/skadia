import { useEffect, useRef, type ChangeEvent } from 'react'

export function isIOSPlatform(
  nav: Pick<Navigator, 'userAgent' | 'platform' | 'maxTouchPoints'> | undefined = typeof navigator !== 'undefined'
    ? navigator
    : undefined,
): boolean {
  if (!nav) return false
  if (/iP(ad|hone|od)/i.test(nav.userAgent)) return true
  return nav.platform === 'MacIntel' && nav.maxTouchPoints > 1
}

// On iOS/iPadOS Safari, combining unregistered extensions (.fit/.tcx/.gpx) with
// concrete UTIs in accept= greys out activity files in the Files picker. Omit
// accept on iOS and rely on explicit client-side + server-side validation.
export function fileAccept(extensions: string, nav?: Parameters<typeof isIOSPlatform>[0]) {
  return isIOSPlatform(nav) ? undefined : extensions
}

export function useFileInput(extensions: string, multiple: boolean, onFiles: (files: File[]) => void) {
  const ref = useRef<HTMLInputElement>(null)
  function onChange(event: ChangeEvent<HTMLInputElement>) {
    const files = Array.from(event.currentTarget.files ?? [])
    event.currentTarget.value = ''
    if (files.length) onFiles(files)
  }
  return {
    choose: () => ref.current?.click(),
    input: { ref, type: 'file', multiple, accept: fileAccept(extensions), onChange },
  }
}

export function externalFiles(event: DragEvent) {
  const data = event.dataTransfer
  return Boolean(
    data &&
      (data.types?.includes('Files') ||
        data.files?.length ||
        Array.from(data.items ?? []).some(item => item.kind === 'file')),
  )
}

export function useWindowFileImport(open: () => void, handleFiles: (files: File[]) => void) {
  useEffect(() => {
    const handleWindowDragOver = (e: DragEvent) => {
      if (externalFiles(e)) {
        e.preventDefault()
        e.stopPropagation()
        open()
      }
    }

    const handleWindowDrop = (e: DragEvent) => {
      if (!externalFiles(e)) return
      e.preventDefault()
      e.stopPropagation()
      const files = Array.from(e.dataTransfer?.files ?? [])
      if (files.length > 0) {
        open()
        handleFiles(files)
      }
    }

    window.addEventListener('dragover', handleWindowDragOver)
    window.addEventListener('drop', handleWindowDrop)
    return () => {
      window.removeEventListener('dragover', handleWindowDragOver)
      window.removeEventListener('drop', handleWindowDrop)
    }
  }, [handleFiles, open])
}
