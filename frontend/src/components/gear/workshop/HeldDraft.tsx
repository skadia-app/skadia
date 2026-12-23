import { useEffect, useRef, useState, type SyntheticEvent } from 'react'
import { Info } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { GearFormDraft } from '@/components/GearForm'
import { primaryClass, secondaryClass } from './controls'

/**
 * Keeps an original page open when its account moves to the workshop while
 * someone is typing. The page switches by itself once the forms are closed,
 * or when the user moves on; the equipment form hands its entries over.
 */
export function useHeldDraft(activated: boolean) {
  const [touched, setTouched] = useState<readonly Element[]>([])
  const [released, setReleased] = useState(false)
  const [postponed, setPostponed] = useState(false)
  const [carried, setCarried] = useState<GearFormDraft>()
  const [, setClosed] = useState(0)
  const draft = useRef<GearFormDraft>(null)
  const held = activated && !released && touched.some(element => element.isConnected)

  // A closed form changes nothing the page renders from, so its removal is watched.
  useEffect(() => {
    if (!held) return
    const observer = new MutationObserver(() => {
      if (!touched.some(element => element.isConnected)) setClosed(count => count + 1)
    })
    observer.observe(document.body, { childList: true, subtree: true })
    return () => observer.disconnect()
  }, [held, touched])

  function touch(event: SyntheticEvent) {
    const target = event.target as Element
    const entry = target.closest('form') ?? (event.type === 'click' ? null : target)
    if (entry) setTouched(entries => (entries.includes(entry) ? entries : [...entries, entry]))
  }

  /** Moves on to the workshop; reports whether entries went along. */
  function release() {
    const entries = draft.current ?? undefined
    setCarried(entries)
    setReleased(true)
    return !!entries
  }

  return {
    held,
    /** The equipment form writes its entries here. */
    draft,
    /** The entries of the equipment form the workshop continues with. */
    carried,
    release,
    notice: held && !postponed && (
      <HeldDraftNotice carries={!!draft.current} onOpen={release} onPostpone={() => setPostponed(true)} />
    ),
    /** Handlers of the element around everything that can be filled in. */
    watch: { onChange: touch, onClick: touch },
  }
}

function HeldDraftNotice({
  carries,
  onOpen,
  onPostpone,
}: {
  carries: boolean
  onOpen: () => void
  onPostpone: () => void
}) {
  const { t } = useTranslation()
  return (
    <div
      role="status"
      className="flex flex-wrap items-start gap-2 rounded-lg border border-neutral-200 px-3 py-2 text-sm dark:border-neutral-800"
    >
      <Info className="mt-0.5 size-4 shrink-0 text-neutral-500" aria-hidden="true" />
      <div className="min-w-60 flex-1 space-y-0.5">
        <p className="font-medium">{t('workshop.detail.held.title')}</p>
        <p className="text-neutral-600 dark:text-neutral-400">
          {t(carries ? 'workshop.detail.held.carry' : 'workshop.detail.held.stay')}
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        <button type="button" className={primaryClass} onClick={onOpen}>
          {t(carries ? 'workshop.detail.held.carryAction' : 'workshop.detail.held.open')}
        </button>
        <button type="button" className={secondaryClass} onClick={onPostpone}>
          {t('workshop.detail.held.later')}
        </button>
      </div>
    </div>
  )
}
