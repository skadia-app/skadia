import { useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { Segment } from '@/api/segments'
import { Pill } from '@/components/ui/Pill'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { segmentDirectionLabel } from '@/lib/segmentDirection'
import { leaderboardPeriodLabel } from '@/lib/segmentLeaderboard'
import type { EmptyReason, ResolvedSelection, SelectionWishes } from '@/lib/segmentSelection'
import type { SegmentTab } from '@/lib/segmentTabs'
import { sportLabel } from '@/lib/sportTaxonomy'

interface EmptyTimesProps {
  list: SegmentTab
  reason: EmptyReason
  segment: Pick<Segment, 'segment_type' | 'climb_type'>
  offer: ResolvedSelection['offer']
  onChange: (change: SelectionWishes) => void
  onReset: () => void
}

/** Why a list has no rows, and what leads to some. */
export function EmptyTimes({ list, reason, segment, offer, onChange, onReset }: EmptyTimesProps) {
  const { t, i18n } = useTranslation()
  const ref = useRef<HTMLDivElement>(null)
  const language = supportedLanguageFrom(i18n.language)

  function wayLabel({ course, sport, direction }: SelectionWishes) {
    if (sport) return sportLabel(sport, undefined, { language })
    if (direction) return segmentDirectionLabel(segment, direction === 'reverse', t)
    const period = offer.courses.find(({ id }) => id === course)
    return period && leaderboardPeriodLabel(period, t)
  }
  function text() {
    if (reason.kind === 'filtered') return t('segmentDetail.selection.noMatch')
    const mine = list === 'mine'
    if (reason.kind === 'none') return mine ? t('segmentDetail.ownTimes.none') : t('segmentsList.leaderboard.empty')
    if (reason.ownTimes) return t('segmentsList.leaderboard.privateOnly')
    const [way] = reason.ways
    if (way.course) return t('segmentsList.leaderboard.emptyPeriod')
    if (way.sport) return mine ? t('segmentDetail.ownTimes.noneInSport') : t('segmentsList.leaderboard.emptySport')
    return mine ? t('segmentDetail.ownTimes.noneInDirection') : t('segmentsList.leaderboard.emptyDirection')
  }

  const buttons: { label?: string; onClick: () => void }[] = []
  if (reason.kind === 'filtered' && reason.reset) {
    buttons.push({ label: t('map.filters.resetFilters'), onClick: onReset })
  }
  if (reason.kind === 'elsewhere') {
    for (const way of reason.ways) buttons.push({ label: wayLabel(way), onClick: () => onChange(way) })
    if (list === 'mine' && offer.tabs.includes('leaderboard')) {
      buttons.push({
        label: t('segmentDetail.ownTimes.showLeaderboard'),
        onClick: () => onChange({ tab: 'leaderboard' }),
      })
    }
    if (reason.ownTimes) {
      buttons.push({ label: t('segmentsList.leaderboard.showMine'), onClick: () => onChange({ tab: 'mine' }) })
    }
  }
  return (
    <div ref={ref} className="space-y-3 py-3 text-sm [overflow-wrap:anywhere]">
      <p>{text()}</p>
      {buttons.length > 0 && (
        <div className="flex flex-wrap gap-2">
          {buttons.map(({ label, onClick }) => (
            <Pill
              key={label}
              onClick={() => {
                // The button disappears with the empty list.
                ref.current?.closest<HTMLElement>('[role="tabpanel"]')?.focus()
                onClick()
              }}
            >
              {label}
            </Pill>
          ))}
        </div>
      )}
    </div>
  )
}
