import { useTranslation } from 'react-i18next'
import { ArrowLeft } from 'lucide-react'
import { ApiError } from '@/api/client'
import type { SegmentFieldChange, SegmentVersionChange } from '@/api/segments'
import { ModalShell } from '@/components/ui/ModalShell'
import { SURFACE_DROPDOWN_OPTIONS, type SegType } from './constants'
import { segmentSportsText } from './segmentSportsText'
import type { SportPredicate } from '@/lib/sportSelection'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { browserTimeZone, zonedDate } from '@/lib/taskSchedule'

/** What the server wants to know before it stores the changes. */
export interface SegmentChangeRefusal {
  changed: SegmentFieldChange[]
  /** number of versions; only the one of today can be corrected */
  versions: number
  state?: string
  comparableDefault: boolean
  currentVersionValidFromAt: string | null
  versionsReadOnly?: boolean
}

/** The refusal in a failed request that needs an answer about its changes, otherwise null. */
export function segmentChangeRefusal(error: unknown): SegmentChangeRefusal | null {
  if (!(error instanceof ApiError) || error.json?.code !== 'segment_change_kind_required') return null
  const { changed, versions, state, comparable_default, current_version_valid_from_at, versions_read_only } = error.json
  return {
    changed: Array.isArray(changed) ? changed : [],
    versions: typeof versions === 'number' ? versions : 1,
    state: typeof state === 'string' && state ? state : undefined,
    comparableDefault: comparable_default === true,
    currentVersionValidFromAt: typeof current_version_valid_from_at === 'string' ? current_version_valid_from_at : null,
    versionsReadOnly: versions_read_only === true,
  }
}

interface Props {
  refusal: SegmentChangeRefusal
  /** Type of the segment before the change. */
  segmentType: SegType
  onAnswer: (change: SegmentVersionChange) => void
  onBack: () => void
}

const FIELD_LABELS: Record<string, string> = {
  segment_type: 'segmentEdit.fields.segmentType',
  allowed_predicates: 'segmentEdit.fields.allowedSports',
  bidirectional: 'segmentEdit.fields.bidirectional',
  surface: 'segmentEditor.sidebar.surface',
  sac_scale: 'segmentEditor.sidebar.sacScale',
  mtb_scale: 'segmentEditor.sidebar.mtbScale',
  difficulty_color: 'segmentEditor.sidebar.difficulty',
}

/** Asks whether the stored values were wrong or whether the new ones apply from now on. Nothing is preselected. */
export function SegmentChangeQuestion({ refusal, segmentType, onAnswer, onBack }: Props) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { changed, versions } = refusal

  const changesWay = changed.some(change => change.concerns === 'way')
  const changesRules = changed.some(change => change.concerns === 'rules')
  const topic = changesWay ? (changesRules ? 'both' : 'way') : 'rules'
  const newType = changed.find(change => change.field === 'segment_type')?.new ?? segmentType

  function valueText(field: string, value: unknown): string {
    if (value == null || value === '') return t('segmentEdit.change.noValue')
    if (typeof value === 'boolean') return value ? t('common.yes') : t('common.no')
    const text = String(value)
    if (field === 'segment_type') return t(`segmentDetail.types.${text}`)
    if (field === 'difficulty_color') return t(`segmentEditor.difficultyColors.${text}`, { defaultValue: text })
    if (field === 'surface' && SURFACE_DROPDOWN_OPTIONS.includes(text)) return t(`segmentsList.surfaces.${text}`)
    return text
  }

  /** null when the change follows from the new type: all sports before and after. */
  function valueTexts(change: SegmentFieldChange): [string, string] | null {
    if (change.field !== 'allowed_predicates') {
      return [valueText(change.field, change.old), valueText(change.field, change.new)]
    }
    const texts = { all: t('segmentEdit.change.allSports'), none: t('segmentEdit.change.noSports') }
    const describe = (value: unknown, type: SegType, grouped: boolean) =>
      value == null
        ? t('segmentEdit.change.anySport')
        : segmentSportsText(value as SportPredicate[], type, language, texts, grouped)
    const both = (grouped: boolean): [string, string] => [
      describe(change.old, segmentType, grouped),
      describe(change.new, newType as SegType, grouped),
    ]
    // Groups can hide a difference in a subtype.
    const [before, after] = both(true)
    if (before !== after) return [before, after]
    return before === texts.all ? null : both(false)
  }

  const answers = [
    {
      kind: 'correction',
      label: t(`segmentEdit.change.${topic}.wrong`),
      effect: t(`segmentEdit.change.${topic}.wrongEffect`),
    },
    {
      kind: 'changed_since',
      label: t(`segmentEdit.change.${topic}.new`),
      effect: t(`segmentEdit.change.${topic}.newEffect`),
    },
  ] as const

  function choose(kind: 'correction' | 'changed_since') {
    if (kind === 'correction') {
      onAnswer({ kind: 'correction' })
      return
    }
    const zone = browserTimeZone()
    onAnswer({
      kind: 'changed_since',
      valid_from_day: zonedDate(new Date(), zone),
      time_zone: zone,
      comparable: refusal.comparableDefault,
    })
  }

  return (
    <ModalShell
      onClose={onBack}
      maxWidth="max-w-md"
      className="mx-3 max-h-[90dvh] space-y-4 overflow-y-auto"
      ariaLabelledBy="segment-change-title"
      ariaDescribedBy="segment-change-list"
    >
      {/* First in the dialog, so that Enter right after saving answers nothing. */}
      <button
        type="button"
        onClick={onBack}
        className="-ml-1 inline-flex cursor-pointer items-center gap-1 rounded px-1 text-sm text-accent-DEFAULT hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
      >
        <ArrowLeft className="h-4 w-4 shrink-0" aria-hidden />
        {t('common.back')}
      </button>
      <h2 id="segment-change-title" className="text-lg font-semibold">
        {t(`segmentEdit.change.${topic}.title`)}
      </h2>
      <dl id="segment-change-list" className="space-y-2 text-sm">
        {changed.map(change => {
          const values = valueTexts(change)
          if (!values) return null
          const [before, after] = values
          const label = FIELD_LABELS[change.field]
          return (
            <div key={change.field}>
              <dt className="text-xs text-neutral-500 dark:text-neutral-400">{label ? t(label) : change.field}</dt>
              <dd className="break-words">
                <span className="text-neutral-500 dark:text-neutral-400">{before}</span>
                <span aria-hidden> → </span>
                <span className="sr-only">{t('segmentEdit.change.becomes')}</span>
                <span className="font-medium">{after}</span>
              </dd>
            </div>
          )
        })}
      </dl>
      <div className="space-y-2">
        {answers.map(answer => (
          <button
            key={answer.kind}
            type="button"
            onClick={() => choose(answer.kind)}
            className="block w-full cursor-pointer rounded-lg border border-neutral-300 px-3 py-2.5 text-left transition-colors hover:border-accent-DEFAULT hover:bg-accent-DEFAULT/10 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:border-neutral-600"
          >
            <span className="block text-sm font-medium">{answer.label}</span>
            <span className="mt-0.5 block text-xs text-neutral-600 dark:text-neutral-400">
              {answer.effect}
              {answer.kind === 'correction' && versions > 1 && ` ${t('segmentEdit.change.onlyToday')}`}
            </span>
          </button>
        ))}
      </div>
      {topic === 'both' && (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('segmentEdit.change.both.hint')}</p>
      )}
    </ModalShell>
  )
}
