import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { disconnectGarmin, updateGarminSettings, type GarminConnection } from '@/api/garminConnection'
import ConfirmModal from '@/components/ConfirmModal'
import { useAccountToday, useUser } from '@/providers/UserProvider'
import type { GarminDialog } from './GarminConnectionPanel'
import { GarminHealthSettings } from './GarminHealth'
import { GARMIN_INTERVALS, garminDay, garminErrorLabel, isEarlierSince } from './garminLabels'
import { ERROR, FIELD, HINT, LABEL, SECONDARY } from './styles'
import { useGarminAction } from './useGarminConnection'

interface Props {
  connection: GarminConnection
  onOpen: (dialog: GarminDialog) => void
}

/** The key, how often to fetch, from which day on, and the end of the connection. */
export function GarminSettings({ connection: c, onOpen }: Props) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const today = useAccountToday()
  const ids = useId()
  const [disconnecting, setDisconnecting] = useState(false)
  const save = useGarminAction(updateGarminSettings)
  const disconnect = useGarminAction(disconnectGarmin)

  return (
    <div className="space-y-5 border-t border-neutral-200 pt-5 dark:border-neutral-800">
      <div className="grid gap-5 sm:grid-cols-2">
        <div>
          <label htmlFor={`${ids}-interval`} className={LABEL}>
            {t('garminConnection.interval.label')}
          </label>
          <select
            id={`${ids}-interval`}
            value={c.interval_minutes}
            disabled={save.isPending}
            onChange={e => save.mutate({ interval_minutes: Number(e.target.value) })}
            className={FIELD}
          >
            {GARMIN_INTERVALS.map(minutes => (
              <option key={minutes} value={minutes}>
                {t(`garminConnection.interval.${minutes}`)}
              </option>
            ))}
          </select>
        </div>
        {/* Starts over with what the server stored. */}
        <SinceField
          key={`${c.since} ${c.earlier_since}`}
          stored={c.earlier_since ?? c.since}
          applies={c.selection_confirmed ? c.since : null}
          disabled={save.isPending}
          today={today}
          onSave={since => save.mutate({ since }, { onSuccess: saved => saved?.earlier_since && onOpen('selection') })}
        />
        <ExpiryField
          key={`expires ${c.key_expires_on}`}
          stored={c.key_expires_on ?? ''}
          disabled={save.isPending}
          today={today}
          onSave={day => save.mutate({ key_expires_on: day || null })}
        />
      </div>

      <GarminHealthSettings connection={c} />

      {save.error && (
        <p role="alert" className={ERROR}>
          {garminErrorLabel(save.error, t, timezone)}
        </p>
      )}

      <div className="flex flex-wrap justify-end gap-2">
        <button type="button" onClick={() => onOpen('key')} className={SECONDARY}>
          {t('garminConnection.key.replace')}
        </button>
        <button
          type="button"
          onClick={() => setDisconnecting(true)}
          className={`${SECONDARY} text-red-700 dark:text-red-400`}
        >
          {t('garminConnection.disconnect.action')}
        </button>
      </div>

      {disconnecting && (
        <ConfirmModal
          title={t('garminConnection.disconnect.title')}
          message={[t('garminConnection.disconnect.removed'), t('garminConnection.disconnect.kept')]}
          confirmLabel={t('garminConnection.disconnect.action')}
          isPending={disconnect.isPending}
          onConfirm={() => disconnect.mutate()}
          onClose={() => setDisconnecting(false)}
        >
          {disconnect.error && (
            <p role="alert" className={ERROR}>
              {garminErrorLabel(disconnect.error, t, timezone)}
            </p>
          )}
        </ConfirmModal>
      )}
    </div>
  )
}

function ExpiryField({
  stored,
  today,
  disabled,
  onSave,
}: {
  stored: string
  today: string
  disabled: boolean
  onSave: (day: string) => void
}) {
  const { t } = useTranslation()
  const ids = useId()
  const [day, setDay] = useState(stored)
  const expired = stored !== '' && stored < today
  return (
    <div className="space-y-2">
      <div>
        <label id={`${ids}-name`} htmlFor={`${ids}-expires`} className={LABEL}>
          {t('garminConnection.key.validUntil')}
        </label>
        <input
          id={`${ids}-expires`}
          type="date"
          value={day}
          min={today}
          disabled={disabled}
          onChange={e => setDay(e.target.value)}
          aria-describedby={`${ids}-hint`}
          className={FIELD}
        />
      </div>
      {day !== stored && (day === '' || day >= today) && (
        <button
          type="button"
          disabled={disabled}
          onClick={() => onSave(day)}
          aria-describedby={`${ids}-name`}
          className={SECONDARY}
        >
          {t('garminConnection.since.apply')}
        </button>
      )}
      <p id={`${ids}-hint`} className={HINT}>
        {expired
          ? t('garminConnection.key.expired', { date: garminDay(stored) })
          : t('garminConnection.key.expiresHint')}
      </p>
    </div>
  )
}

function SinceField({
  stored,
  applies,
  today,
  disabled,
  onSave,
}: {
  stored: string
  /** The first day of the confirmed selection, null without one. */
  applies: string | null
  today: string
  disabled: boolean
  onSave: (since: string) => void
}) {
  const { t } = useTranslation()
  const ids = useId()
  const [all, setAll] = useState(stored === 'all')
  const [day, setDay] = useState(stored === 'all' ? '' : stored)
  const since = all ? 'all' : day
  const valid = all || (day >= '1970-01-01' && day <= today)

  return (
    <div className="space-y-2">
      <div>
        <label id={`${ids}-name`} htmlFor={`${ids}-since`} className={LABEL}>
          {t('garminConnection.since.label')}
        </label>
        <div className="flex flex-col gap-2 sm:flex-row">
          <select
            id={`${ids}-since`}
            value={all ? 'all' : 'day'}
            disabled={disabled}
            onChange={e => setAll(e.target.value === 'all')}
            aria-describedby={`${ids}-hint`}
            className={FIELD}
          >
            <option value="day">{t('garminConnection.since.day')}</option>
            <option value="all">{t('garminConnection.since.all')}</option>
          </select>
          {!all && (
            <input
              type="date"
              value={day}
              min="1970-01-01"
              max={today}
              disabled={disabled}
              onChange={e => setDay(e.target.value)}
              aria-label={t('garminConnection.since.day')}
              className={FIELD}
            />
          )}
        </div>
      </div>
      {since !== stored && valid && (
        <button
          type="button"
          disabled={disabled}
          onClick={() => onSave(since)}
          aria-describedby={`${ids}-name`}
          className={SECONDARY}
        >
          {t('garminConnection.since.apply')}
        </button>
      )}
      <p id={`${ids}-hint`} className={HINT}>
        {t(
          since !== stored && valid && applies !== null && isEarlierSince(since, applies)
            ? 'garminConnection.since.earlierHint'
            : 'garminConnection.since.laterHint',
        )}
      </p>
    </div>
  )
}
