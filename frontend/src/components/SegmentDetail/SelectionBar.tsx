import { useId, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown } from 'lucide-react'
import { NO_GEAR, NO_SUB_TYPE, type Segment } from '@/api/segments'
import DateRangePicker from '@/components/DateRangePicker'
import { ModalHeader } from '@/components/ui/ModalHeader'
import { ModalShell } from '@/components/ui/ModalShell'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { fmtDateCompact } from '@/lib/format'
import { segmentDirectionLabel } from '@/lib/segmentDirection'
import { leaderboardPeriodLabel } from '@/lib/segmentLeaderboard'
import { PERIOD_WORDS, type ResolvedSelection, type SelectionWishes } from '@/lib/segmentSelection'
import { sportLabel } from '@/lib/sportTaxonomy'
import { cn } from '@/lib/utils'

interface SelectionBarProps {
  segment: Pick<Segment, 'segment_type' | 'climb_type'>
  resolved: ResolvedSelection
  onChange: (change: SelectionWishes) => void
  onReset: () => void
}

/** What the page shows: fields side by side on a wide screen, two buttons with sheets on a narrow one. */
export function SelectionBar(props: SelectionBarProps) {
  const wide = useMediaQuery('(min-width: 1024px)', true)
  return wide ? <WideSelection {...props} /> : <NarrowSelection {...props} />
}

const focusRing =
  'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT'
const chosenClass = 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 font-medium'

interface Field {
  key: string
  label: string
  value: string
  options: { value: string; label: string }[]
  onChange: (value: string) => void
}

/** The fields with a choice, in the order in which they are shown. */
function useFields({ segment, resolved, onChange }: SelectionBarProps): Field[] {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const { selection, offer, gearRests } = resolved
  const all = { value: '', label: t('common.all') }
  const fields: Field[] = [
    {
      key: 'sport',
      label: t('segmentDetail.performanceFilters.sport'),
      value: selection.sport ?? '',
      options: offer.sports.map(id => ({ value: id, label: sportLabel(id, undefined, { language }) })),
      onChange: sport => onChange({ sport }),
    },
    {
      key: 'subType',
      label: t('segmentsList.leaderboard.subType'),
      value: selection.subType ?? '',
      options: offer.subTypes.length
        ? [
            all,
            ...offer.subTypes.map(id => ({
              value: id,
              label:
                id === NO_SUB_TYPE
                  ? t('segmentsList.leaderboard.noSubType')
                  : sportLabel(selection.sport ?? '', id, { language }),
            })),
          ]
        : [],
      onChange: subType => onChange({ subType: subType || undefined }),
    },
    {
      key: 'electric',
      label: t('segmentsList.leaderboard.electric'),
      value: selection.electric ?? '',
      options: offer.electric
        ? [
            all,
            { value: 'exclude_electric', label: t('segmentsList.leaderboard.withoutElectric') },
            { value: 'only_electric', label: t('segmentsList.leaderboard.onlyElectric') },
          ]
        : [],
      onChange: electric => onChange({ electric: electric || undefined }),
    },
    {
      key: 'direction',
      label: t('segmentDetail.performanceFilters.direction'),
      value: selection.direction,
      options: offer.directions.map(id => ({ value: id, label: segmentDirectionLabel(segment, id === 'reverse', t) })),
      onChange: direction => onChange({ direction }),
    },
    {
      key: 'course',
      label: t('segmentsList.leaderboard.period'),
      value: selection.course ?? '',
      options: offer.courses.map(course => ({ value: course.id, label: leaderboardPeriodLabel(course, t) })),
      onChange: course => onChange({ course }),
    },
    {
      key: 'gear',
      label: t('segmentDetail.selection.gear'),
      value: selection.gear ?? '',
      options:
        offer.gears.length && !gearRests
          ? [
              all,
              ...offer.gears.map(({ id, name }) => ({
                value: id,
                label: id === NO_GEAR ? t('segmentDetail.selection.noGear') : name,
              })),
            ]
          : [],
      onChange: gear => onChange({ gear: gear || undefined }),
    },
  ]
  return fields.filter(field => field.options.length > 1)
}

function FieldSelect({ field, id, className }: { field: Field; id?: string; className: string }) {
  return (
    <select id={id} className={className} value={field.value} onChange={event => field.onChange(event.target.value)}>
      {field.options.map(option => (
        <option key={option.value} value={option.value} className="bg-white dark:bg-neutral-900">
          {option.label}
        </option>
      ))}
    </select>
  )
}

function useCustomRange({ days, selection }: ResolvedSelection) {
  const { t } = useTranslation()
  const custom = typeof selection.period === 'object'
  const day = (value: string) => fmtDateCompact(value, 'UTC')
  let label = t('segmentDetail.selection.custom')
  if (custom && days.from && days.to) label = `${day(days.from)} – ${day(days.to)}`
  else if (custom && days.from) label = t('dateRangePicker.from', { date: day(days.from) })
  else if (custom && days.to) label = t('dateRangePicker.to', { date: day(days.to) })
  return { custom, label }
}

/** The period with one click, or a calendar for "from - to". */
function PeriodChoice({
  resolved,
  onChange,
  inDialog,
}: Pick<SelectionBarProps, 'resolved' | 'onChange'> & { inDialog?: boolean }) {
  const { t } = useTranslation()
  const [calendarOpen, setCalendarOpen] = useState(false)
  const customRef = useRef<HTMLButtonElement>(null)
  const { custom, label } = useCustomRange(resolved)
  const { period } = resolved.selection
  const buttonClass = (active: boolean) =>
    cn(
      'cursor-pointer text-sm transition-colors border-neutral-300 dark:border-neutral-600',
      focusRing,
      inDialog
        ? 'w-full rounded-lg border px-3 py-2.5 text-left'
        : 'px-3 py-1.5 whitespace-nowrap border-y border-r first:border-l first:rounded-l-lg last:rounded-r-lg',
      active
        ? cn(
            chosenClass,
            'text-neutral-900 dark:text-neutral-100',
            inDialog ? 'border-accent-DEFAULT dark:border-accent-DEFAULT' : 'ring-1 ring-inset ring-accent-DEFAULT',
          )
        : 'text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800',
    )
  return (
    <div className={inDialog ? undefined : 'relative w-fit'}>
      <div role="group" aria-label={t('segmentDetail.selection.period')} className={inDialog ? 'space-y-2' : 'flex'}>
        {[undefined, ...PERIOD_WORDS].map(word => (
          <button
            key={word ?? 'all'}
            type="button"
            aria-pressed={period === word}
            className={buttonClass(period === word)}
            onClick={() => onChange({ period: word })}
          >
            {t(`segmentDetail.selection.${word ?? 'all'}`)}
          </button>
        ))}
        <button
          ref={customRef}
          type="button"
          aria-pressed={custom}
          aria-expanded={calendarOpen}
          className={buttonClass(custom)}
          onClick={() => setCalendarOpen(open => !open)}
        >
          {label}
        </button>
      </div>
      {calendarOpen && (
        <DateRangePicker
          dateFrom={resolved.days.from ?? ''}
          dateTo={resolved.days.to ?? ''}
          onChange={(from, to) => onChange({ period: { from, to } })}
          defaultOpen
          openerRef={customRef}
          align="left"
          inDialog={inDialog}
          onClose={() => setCalendarOpen(false)}
        />
      )}
    </div>
  )
}

function ResetButton({ onReset }: { onReset: () => void }) {
  const { t } = useTranslation()
  return (
    <button
      type="button"
      onClick={onReset}
      className="shrink-0 cursor-pointer rounded text-sm text-accent-DEFAULT hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
    >
      {t('common.reset')}
    </button>
  )
}

/** The reset button disappears with its last filter, so the focus moves to the selection itself. */
function useReset(onReset: () => void) {
  const ref = useRef<HTMLElement>(null)
  return {
    ref,
    reset: () => {
      onReset()
      ref.current?.focus()
    },
  }
}

function WideSelection(props: SelectionBarProps) {
  const { t } = useTranslation()
  const fields = useFields(props)
  const { resolved, onChange, onReset } = props
  const { ref, reset } = useReset(onReset)
  return (
    <section ref={ref} tabIndex={-1} aria-label={t('segmentDetail.selection.title')} className="space-y-3 outline-none">
      <PeriodChoice resolved={resolved} onChange={onChange} />
      {(fields.length > 0 || resolved.resettable) && (
        <div className="flex flex-wrap items-center gap-2">
          {fields.map(field => (
            <label
              key={field.key}
              className="flex max-w-full min-w-0 items-center gap-1.5 rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 pl-3 text-sm focus-within:ring-2 focus-within:ring-accent-DEFAULT"
            >
              <span className="shrink-0 text-neutral-500 dark:text-neutral-400">{field.label}</span>
              <FieldSelect
                field={field}
                className="field-sizing-content max-w-64 min-w-0 cursor-pointer truncate rounded-lg bg-transparent py-1.5 pr-2 font-medium text-neutral-900 dark:text-neutral-100 outline-none"
              />
            </label>
          ))}
          {resolved.resettable && <ResetButton onReset={reset} />}
        </div>
      )}
    </section>
  )
}

function Sheet({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const titleId = useId()
  return (
    <ModalShell
      onClose={onClose}
      ariaLabelledBy={titleId}
      maxWidth="max-w-none"
      className="max-h-[85dvh] w-full min-w-0 self-end space-y-4 overflow-y-auto rounded-b-none p-4"
    >
      <ModalHeader titleId={titleId} onClose={onClose}>
        {title}
      </ModalHeader>
      {children}
    </ModalShell>
  )
}

function SheetButton({ active, onClick, children }: { active: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      aria-haspopup="dialog"
      onClick={onClick}
      className={cn(
        'flex min-w-0 cursor-pointer items-center justify-between gap-2 rounded-lg border px-3 py-2.5 text-left text-sm text-neutral-900 dark:text-neutral-100 transition-colors',
        focusRing,
        active
          ? cn('border-accent-DEFAULT', chosenClass)
          : 'border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-800',
      )}
    >
      <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
      <ChevronDown className="h-4 w-4 shrink-0" aria-hidden="true" />
    </button>
  )
}

function NarrowSelection(props: SelectionBarProps) {
  const { t, i18n } = useTranslation()
  const [sheet, setSheet] = useState<'period' | 'filters' | null>(null)
  const fields = useFields(props)
  const { segment, resolved, onChange, onReset } = props
  const { ref, reset } = useReset(onReset)
  const { label } = useCustomRange(resolved)
  const { selection, offer, filterCount, resettable } = resolved
  const { period } = selection
  const close = () => setSheet(null)
  const sport = sportLabel(selection.sport ?? '', undefined, { language: supportedLanguageFrom(i18n.language) })
  const hasLine = offer.sports.length > 1 || offer.directions.length > 1
  return (
    <section ref={ref} tabIndex={-1} aria-label={t('segmentDetail.selection.title')} className="space-y-2 outline-none">
      <div className="grid grid-cols-2 gap-2">
        <SheetButton active={!!period} onClick={() => setSheet('period')}>
          {typeof period === 'object' ? label : t(`segmentDetail.selection.${period ?? 'all'}`)}
        </SheetButton>
        {fields.length > 0 && (
          <SheetButton active={filterCount > 0} onClick={() => setSheet('filters')}>
            {filterCount > 0
              ? t('segmentDetail.selection.filtersSet', { count: filterCount })
              : t('segmentDetail.selection.filters')}
          </SheetButton>
        )}
      </div>
      {(hasLine || resettable) && (
        <div className="flex items-start justify-between gap-3 text-sm text-neutral-500 dark:text-neutral-400">
          <p className="min-w-0 [overflow-wrap:anywhere]">
            {hasLine &&
              (offer.directions.length > 0
                ? t('segmentDetail.selection.sportAndDirection', {
                    sport,
                    direction: segmentDirectionLabel(segment, selection.direction === 'reverse', t),
                  })
                : sport)}
          </p>
          {resettable && <ResetButton onReset={reset} />}
        </div>
      )}
      {sheet === 'period' && (
        <Sheet title={t('segmentDetail.selection.period')} onClose={close}>
          <PeriodChoice
            resolved={resolved}
            inDialog
            onChange={change => {
              onChange(change)
              close()
            }}
          />
        </Sheet>
      )}
      {sheet === 'filters' && (
        <Sheet title={t('segmentDetail.selection.filters')} onClose={close}>
          {fields.map(field => (
            <label key={field.key} className="block text-sm font-medium">
              {field.label}
              <FieldSelect
                field={field}
                className="mt-1 block w-full min-w-0 rounded-lg border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 px-3 py-2.5 text-base font-normal focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
              />
            </label>
          ))}
          <button
            type="button"
            onClick={close}
            className="w-full cursor-pointer rounded-lg bg-accent-DEFAULT px-3 py-2.5 text-sm font-medium text-white transition-colors hover:bg-accent-600"
          >
            {t('segmentDetail.selection.done')}
          </button>
        </Sheet>
      )}
    </section>
  )
}
