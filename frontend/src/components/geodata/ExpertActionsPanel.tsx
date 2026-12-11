// Actions without an area equivalent ("Experten-Aktionen"): enrichment
// retry and lift segment import. Landmarks are rebuilt by the area action
// "Alle abgeleiteten Daten neu bauen"; routing segments are built per cell when the
// server setting builds them here.
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { retryMapEnrichment } from '@/api/geodata'
import { importLifts } from '@/api/osm'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useToast } from '@/lib/toast'
import { expertActionErrorText } from './geodataLabels'

const buttonClass =
  'px-3 py-1.5 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap'

interface ExpertAction {
  key: string
  title: string
  description: string
  button: string
  disabledHint?: string
  disabled: boolean
  pending: boolean
  run: () => void
}

function ActionRow({ action }: { action: ExpertAction }) {
  return (
    <li className="flex items-start justify-between gap-4 py-3">
      <div className="min-w-0">
        <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200">{action.title}</p>
        <p className="text-xs text-neutral-500 dark:text-neutral-400 mt-0.5">{action.description}</p>
        {action.disabled && action.disabledHint && (
          <p className="text-xs text-neutral-400 dark:text-neutral-500 mt-0.5">{action.disabledHint}</p>
        )}
      </div>
      <button
        type="button"
        className={buttonClass}
        disabled={action.disabled || action.pending}
        onClick={action.run}
        aria-label={action.title}
      >
        {action.button}
      </button>
    </li>
  )
}

export interface ExpertActionsPanelProps {
  /** Map data exists, which the enrichment and the lift import need. */
  hasOsmData: boolean
}

export function ExpertActionsPanel({ hasOsmData }: ExpertActionsPanelProps) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { data: caps } = useCapabilities()

  const started = (title: string) => addToast({ type: 'info', title })
  const failed = (err: unknown) =>
    addToast({
      type: 'error',
      title: t('geodata.expert.startFailed'),
      message: expertActionErrorText(err),
      duration: 0,
    })

  const enrichmentMut = useMutation({
    mutationFn: retryMapEnrichment,
    onSuccess: () => started(t('geodata.expert.enrichment.started')),
    onError: failed,
  })
  const liftsMut = useMutation({
    mutationFn: importLifts,
    onSuccess: data =>
      addToast({ type: 'success', title: t('geodata.expert.lifts.imported', { count: data.imported }) }),
    onError: failed,
  })

  const actions: ExpertAction[] = []
  if (featureAvailable(caps, 'osm_enrichment')) {
    actions.push({
      key: 'enrichment',
      title: t('geodata.expert.enrichment.title'),
      description: t('geodata.expert.enrichment.description'),
      button: t('geodata.expert.enrichment.button'),
      disabledHint: t('geodata.expert.needsMapData'),
      disabled: !hasOsmData,
      pending: enrichmentMut.isPending,
      run: () => enrichmentMut.mutate(),
    })
  }
  if (featureAvailable(caps, 'segment_osm_lift_import')) {
    actions.push({
      key: 'lifts',
      title: t('geodata.expert.lifts.title'),
      description: t('geodata.expert.lifts.description'),
      button: t('geodata.expert.lifts.button'),
      disabledHint: t('geodata.expert.needsMapData'),
      disabled: !hasOsmData,
      pending: liftsMut.isPending,
      run: () => liftsMut.mutate(),
    })
  }

  if (actions.length === 0) {
    return <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.expert.none')}</p>
  }
  return (
    <div className="space-y-1">
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('geodata.expert.intro')}</p>
      <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
        {actions.map(a => (
          <ActionRow key={a.key} action={a} />
        ))}
      </ul>
    </div>
  )
}
