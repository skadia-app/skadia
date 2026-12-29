import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { useGpxRouteSaves } from './useGpxRouteSaves'
import { useGpxInput } from '@/components/GpxFileBoundary'
import { refreshToken } from '@/lib/auth'
import { authSession, useAuthSessionRevision } from '@/lib/authSession'
import { fileProblem, type GpxResult } from '@/lib/gpx/preview'
import { changeChoice, type Choice, type GpxSelection, initialSelection } from '@/lib/gpx/selection'

type Problem =
  | Exclude<GpxResult, { preview: unknown }>
  | { error: 'busy' | 'multiple' | 'session' | 'plannerUnavailable' | 'handoffFailed' }
interface View {
  selection: GpxSelection | null
  open: boolean
  reading: boolean
  problem: Problem | null
}
const empty: View = { selection: null, open: false, reading: false, problem: null }

/** One worker per attempt. No raw file, parser error or preview enters navigation or a query cache. */
export function useGpxPreview(canOpen: () => boolean) {
  const revision = useAuthSessionRevision()
  const [view, setView] = useState<View>(empty)
  const saves = useGpxRouteSaves(view.selection?.preview ?? null)
  const allowed = useRef(canOpen)
  useLayoutEffect(() => {
    allowed.current = canOpen
  }, [canOpen])
  const active = useRef<Worker | null>(null)
  const live = useRef(false)
  const verified = useRef(true)
  const stop = useCallback(() => {
    const worker = active.current
    active.current = null
    worker?.terminate()
  }, [])
  const remove = useCallback(() => {
    stop()
    setView(empty)
  }, [stop])

  useLayoutEffect(() => {
    const signal = authSession.streams.signal
    live.current = true
    verified.current = true
    let generation = 0
    function invalidate() {
      generation++
      live.current = false
      remove()
    }
    function hide() {
      generation++
      verified.current = false
      flushSync(remove)
    }
    function show(event: PageTransitionEvent) {
      if (!event.persisted) return
      hide()
      const current = generation
      void refreshToken().then(ok => {
        if (!live.current || signal.aborted || current !== generation) return
        verified.current = ok
        if (!ok) setView({ ...empty, problem: { error: 'session' } })
      })
    }
    signal.addEventListener('abort', invalidate, { once: true })
    window.addEventListener('pagehide', hide)
    window.addEventListener('pageshow', show)
    return () => {
      live.current = false
      stop()
      signal.removeEventListener('abort', invalidate)
      window.removeEventListener('pagehide', hide)
      window.removeEventListener('pageshow', show)
    }
  }, [revision, remove, stop])

  function blocked(): Problem | null {
    if (!verified.current || revision !== authSession.revision) return { error: 'session' }
    if (saves.pendingId !== null || !allowed.current() || otherDialogOpen()) return { error: 'busy' }
    return null
  }
  function report(problem: Problem) {
    setView(old => ({ ...old, reading: false, problem }))
  }
  function read(files: File[]) {
    if (!live.current || revision !== authSession.revision) return
    stop()
    const unavailable = blocked()
    if (unavailable) return report(unavailable)
    if (files.length !== 1) return report({ error: files.length ? 'multiple' : 'file' })
    const error = fileProblem(files[0])
    if (error) return report({ error })
    setView(old => ({ ...old, reading: true, problem: null }))
    try {
      const worker = new Worker(new URL('../lib/gpx/reader.worker.ts', import.meta.url), { type: 'module' })
      active.current = worker
      const finish = (result: GpxResult) => {
        if (active.current !== worker || !live.current || revision !== authSession.revision) return
        stop()
        if ('error' in result) return report(result)
        const problem = blocked()
        if (problem) return report(problem)
        setView({ selection: initialSelection(result.preview), open: true, reading: false, problem: null })
      }
      worker.onmessage = ({ data }: MessageEvent<GpxResult>) => finish(data)
      worker.onmessageerror = () => finish({ error: 'read' })
      worker.onerror = event => {
        event.preventDefault()
        finish({ error: 'read' })
      }
      worker.postMessage(files[0])
    } catch {
      stop()
      report({ error: 'read' })
    }
  }

  const picker = useGpxInput(read)
  function choose() {
    const problem = blocked()
    if (!problem) return picker.choose()
    stop()
    report(problem)
  }
  function change(action: Choice) {
    setView(old =>
      old.selection && old.selection.preview === view.selection?.preview
        ? { ...old, selection: changeChoice(old.selection, action) }
        : old,
    )
  }
  function cancel() {
    stop()
    setView(old => ({ ...old, reading: false, problem: null }))
  }
  function close() {
    stop()
    setView(old => ({ ...old, reading: false, open: false, problem: null }))
  }
  function reopen() {
    const problem = blocked()
    if (problem) return report(problem)
    setView(old => (old.selection ? { ...old, open: true, problem: null } : old))
  }
  const restore = useCallback(
    (selection: GpxSelection, problem: Problem | null = null) => {
      stop()
      setView({ selection, open: true, reading: false, problem })
    },
    [stop],
  )
  return { ...view, ...picker, saves, choose, change, cancel, close, remove, reopen, restore }
}

export type GpxControls = ReturnType<typeof useGpxPreview>

// The local preview dialog itself accepts replacements. Other dialogs may
// belong to the header or a child component outside the page's state.
export function otherDialogOpen() {
  return Array.from(
    document.querySelectorAll('[aria-modal="true"], [data-file-import] [role="dialog"], dialog[open]'),
  ).some(dialog => !dialog.querySelector('[data-gpx-preview]'))
}
