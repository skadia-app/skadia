import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import {
  useCommitWorkshop,
  usePreviewWorkshop,
  useWorkshopScope,
  type WorkshopCommitRequest,
  type WorkshopPreview,
  type WorkshopRequest,
  type WorkshopResult,
  type WorkshopTarget,
} from '@/api/workshop'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { ChangePreviewContent } from './ChangePreviewContent'
import { previewIssues } from './previewIssues'
import { previewFailure, workshopProblemMessage, workshopRecovery } from './workshopProblem'
import { PrimaryAction, primaryClass, secondaryClass } from './controls'

interface ChangePreviewProps {
  request: WorkshopRequest
  zone: string
  onBack: () => void
  onCommitted: (result: WorkshopResult) => void
  targetLabel?: (target: WorkshopTarget) => string | undefined
  /** The changes come straight from a button, so leaving gives them up instead of returning to a form. */
  direct?: boolean
  children?: (preview: WorkshopPreview) => ReactNode
}

type Failure = ReturnType<typeof previewFailure>

type Stage =
  | { kind: 'loading' }
  | { kind: 'review'; preview: WorkshopPreview }
  | { kind: 'failed'; error: Failure; retryCommit?: WorkshopCommitRequest }
  | { kind: 'committing' }
  | { kind: 'complete' }

export function ChangePreview(props: ChangePreviewProps) {
  // A different request always has its own confirmation lifecycle.
  return <ScopedPreview key={props.request.requestId} {...props} />
}

function ScopedPreview(props: ChangePreviewProps) {
  const scope = useWorkshopScope()
  const [opened] = useState(scope)
  if (!scope.signedIn || opened.key.some((part, index) => part !== scope.key[index])) return null
  return <PreviewDialog {...props} scope={scope} />
}

function PreviewDialog({
  request,
  zone,
  onBack,
  onCommitted,
  targetLabel,
  direct,
  children,
  scope,
}: ChangePreviewProps & { scope: ReturnType<typeof useWorkshopScope> }) {
  const { t } = useTranslation()
  const titleId = useId()
  const { mutateAsync: previewBatch } = usePreviewWorkshop()
  const { mutateAsync: commitBatch } = useCommitWorkshop()
  const [stage, setStage] = useState<Stage>({ kind: 'loading' })
  const [initial] = useState(() => structuredClone(request))
  const batch = useRef(initial)
  const mounted = useRef(false)
  const busy = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const active = useCallback(() => mounted.current && scope.active(), [scope])

  const load = useCallback(async () => {
    if (busy.current || !active()) return
    busy.current = true
    setStage({ kind: 'loading' })
    try {
      const result = await previewBatch(batch.current)
      if (!active()) return
      if (result.revision !== batch.current.revision || !result.digest) {
        setStage({ kind: 'failed', error: { kind: 'changed' } })
        return
      }
      setStage({ kind: 'review', preview: result })
    } catch (error) {
      if (!active()) return
      setStage({ kind: 'failed', error: previewFailure(error) })
    } finally {
      busy.current = false
    }
  }, [active, previewBatch])

  useEffect(() => {
    void load()
  }, [load])

  async function commit(body: WorkshopCommitRequest) {
    if (busy.current || !active()) return
    busy.current = true
    setStage({ kind: 'committing' })
    let result: WorkshopResult
    try {
      result = await commitBatch(body)
    } catch (error) {
      if (active()) {
        const problem = previewFailure(error)
        // If the server may have applied the write, only replay the exact
        // request until its receipt or a definitive rejection is returned.
        setStage({ kind: 'failed', error: problem, retryCommit: problem === 'failed' ? body : undefined })
      }
      return
    } finally {
      busy.current = false
    }
    if (!active()) return
    setStage({ kind: 'complete' })
    onCommitted(result)
  }

  const uncertain = stage.kind === 'failed' && stage.retryCommit
  const recovery =
    stage.kind === 'failed' && typeof stage.error === 'object' ? workshopRecovery(stage.error) : undefined
  // Entries that must not simply be sent again on a newer state go back to their editor.
  const outdated = recovery === 'reload'
  const canGoBack = stage.kind !== 'committing'
  const goBack = () => {
    if (!canGoBack) return
    // The change may have been saved or the page may show outdated entries; the entered draft stays.
    if (stage.kind === 'failed') void scope.invalidate()
    onBack()
  }
  const preview = stage.kind === 'review' ? stage.preview : undefined
  const blocked = !!preview && previewIssues(preview).blocked

  return createPortal(
    <ModalShell
      onClose={goBack}
      ariaLabelledBy={titleId}
      maxWidth="max-w-2xl"
      className="mx-3 flex max-h-[90dvh] w-full flex-col overflow-hidden p-0"
    >
      <h2 id={titleId} className="px-4 pt-4 text-lg font-semibold wrap-anywhere sm:px-6 sm:pt-6">
        {t('workshop.editor.review')}
      </h2>
      {/* Texts for screen readers are placed absolutely; they belong to the area that scrolls, not to the dialog. */}
      <div className="relative min-h-0 overflow-y-auto px-4 py-4 sm:px-6">
        {(stage.kind === 'loading' || stage.kind === 'committing') && (
          <p role="status" className="flex items-center gap-2 text-sm text-neutral-600 dark:text-neutral-400">
            <Spinner className="shrink-0" />
            {t(stage.kind === 'loading' ? 'workshop.changes.preview.loading' : 'workshop.changes.preview.saving')}
          </p>
        )}
        {stage.kind === 'complete' && <p role="status">{t('workshop.changes.preview.saved')}</p>}
        {stage.kind === 'failed' && (
          <p
            role="alert"
            className="rounded-lg border border-rose-200 bg-rose-50 px-3 py-2 text-sm text-rose-800 dark:border-rose-800 dark:bg-rose-950/30 dark:text-rose-200"
          >
            {outdated
              ? t('workshop.changes.preview.errors.outdated')
              : typeof stage.error === 'object'
                ? workshopProblemMessage(stage.error, t)
                : t(`workshop.changes.preview.errors.${uncertain ? 'uncertain' : stage.error}`)}
            {uncertain && <span className="mt-1 block">{t('workshop.changes.preview.errors.uncertainClose')}</span>}
          </p>
        )}
        {preview && (
          <div className="space-y-4">
            <ChangePreviewContent preview={preview} zone={zone} targetLabel={targetLabel} />
            {children?.(preview)}
          </div>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-neutral-200 px-4 py-3 dark:border-neutral-800 sm:px-6">
        <PrimaryAction
          hidden={!preview}
          problem={blocked ? t('workshop.changes.preview.blockedConfirm') : undefined}
          label={t('workshop.changes.preview.confirm')}
          onAction={() => preview && void commit({ ...batch.current, digest: preview.digest })}
        >
          <button type="button" className={secondaryClass} disabled={!canGoBack} onClick={goBack}>
            {t(
              stage.kind === 'complete' || uncertain
                ? 'common.close'
                : direct
                  ? 'common.cancel'
                  : 'workshop.changes.preview.back',
            )}
          </button>
        </PrimaryAction>
        {recovery === 'retry' && (
          <button type="button" className={primaryClass} onClick={() => void load()}>
            {t('workshop.changes.preview.checkAgain')}
          </button>
        )}
        {stage.kind === 'failed' && stage.error === 'failed' && (
          <button
            type="button"
            className={primaryClass}
            onClick={() => {
              if (stage.retryCommit) void commit(stage.retryCommit)
              else void load()
            }}
          >
            {t(stage.retryCommit ? 'workshop.changes.preview.retrySave' : 'workshop.changes.preview.retryPreview')}
          </button>
        )}
      </div>
    </ModalShell>,
    document.body,
  )
}
