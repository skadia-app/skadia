import { createContext, useContext, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useMatch } from 'react-router-dom'
import { externalFiles, useFileInput } from '@/hooks/useFileInput'

type Receiver = (files: File[]) => void
const DropTarget = createContext<{ receiver: { current: Receiver | null }; dragging: boolean } | null>(null)

function droppedFiles(data: DataTransfer): File[] {
  try {
    const files = Array.from(data.files)
    const items = Array.from(data.items ?? []).filter(item => item.kind === 'file')
    if (items.length && items.length !== files.length) return []
    if (items.some(item => item.webkitGetAsEntry?.()?.isDirectory)) return []
    return files
  } catch {
    return []
  }
}

/** Mount above route loading and error fallbacks. Only the explicit import control
 * opts out of capture on the two local preview pages. */
export function GpxFileBoundary({ children, onUnavailable }: { children: ReactNode; onUnavailable: () => void }) {
  const { t } = useTranslation()
  const map = useMatch('/map')
  const routes = useMatch('/routes')
  const target = map ? 'map' : routes ? 'routes' : null
  const receiver = useMemo<{ current: Receiver | null }>(() => ({ current: null }), [target])
  const [dragging, setDragging] = useState(false)
  const unavailable = useRef(onUnavailable)
  useLayoutEffect(() => {
    unavailable.current = onUnavailable
  }, [onUnavailable])
  useLayoutEffect(() => {
    if (!target) return
    const reset = () => setDragging(false)
    function receive(data: DataTransfer) {
      reset()
      if (receiver.current) receiver.current(droppedFiles(data))
      else unavailable.current()
    }
    function capture(event: DragEvent) {
      const data = event.dataTransfer
      if (!data || (!externalFiles(event) && !data.types?.includes('text/uri-list'))) return
      if (event.target instanceof Element && event.target.closest('[data-file-import]')) {
        reset()
        return
      }
      event.preventDefault()
      event.stopPropagation()
      if (event.type === 'drop') {
        receive(data)
      } else {
        data.dropEffect = 'copy'
        setDragging(true)
      }
    }
    function leave(event: DragEvent) {
      if (!event.relatedTarget) reset()
    }
    window.addEventListener('dragenter', capture, true)
    window.addEventListener('dragover', capture, true)
    window.addEventListener('drop', capture, true)
    window.addEventListener('dragleave', leave, true)
    window.addEventListener('dragend', reset, true)
    window.addEventListener('blur', reset)
    return () => {
      reset()
      window.removeEventListener('dragenter', capture, true)
      window.removeEventListener('dragover', capture, true)
      window.removeEventListener('drop', capture, true)
      window.removeEventListener('dragleave', leave, true)
      window.removeEventListener('dragend', reset, true)
      window.removeEventListener('blur', reset)
    }
  }, [target, receiver])
  return (
    <DropTarget.Provider value={{ receiver, dragging }}>
      {children}
      {target && dragging && (
        <div className="pointer-events-none fixed inset-x-1 top-15 bottom-1 z-[100] grid place-items-center rounded-lg border-2 border-dashed border-accent-DEFAULT bg-accent-DEFAULT/10">
          <span className="rounded-lg bg-white px-4 py-2 font-medium text-neutral-900 shadow-lg dark:bg-neutral-900 dark:text-neutral-100">
            {t('gpx.drop')}
          </span>
        </div>
      )}
    </DropTarget.Provider>
  )
}

export function useGpxInput(onFiles: Receiver) {
  const target = useContext(DropTarget)
  const receiver = target?.receiver
  useLayoutEffect(() => {
    if (!receiver) return
    receiver.current = onFiles
    return () => {
      if (receiver.current === onFiles) receiver.current = null
    }
  }, [receiver, onFiles])
  return { ...useFileInput('.gpx', false, onFiles), dragging: target?.dragging ?? false }
}
