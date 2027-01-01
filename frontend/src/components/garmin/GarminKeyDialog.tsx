import { useId, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { connectGarmin, replaceGarminKey } from '@/api/garminConnection'
import { ModalHeader } from '@/components/ui/ModalHeader'
import { ModalShell } from '@/components/ui/ModalShell'
import { Spinner } from '@/components/ui/Spinner'
import { addDays } from '@/lib/accountDay'
import { useAccountToday, useUser } from '@/providers/UserProvider'
import { GARMIN_KEY_PAGE, garminErrorLabel } from './garminLabels'
import { CHECKBOX, ERROR, FIELD, HINT, LABEL, LINK, PRIMARY, SECONDARY } from './styles'
import { useGarminAction } from './useGarminConnection'

type Range = 'recent' | 'day' | 'all'

interface Props {
  /** Enter another key for the account that is connected. */
  replace?: boolean
  onDone: () => void
  onClose: () => void
}

/** Asks for the key that Garmin issued, and when connecting for the first day to import and for health values. */
export function GarminKeyDialog({ replace = false, onDone, onClose }: Props) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const today = useAccountToday()
  const ids = useId()
  const [key, setKey] = useState('')
  const [expires, setExpires] = useState('')
  const [range, setRange] = useState<Range>('all')
  const [health, setHealth] = useState(true)
  const [day, setDay] = useState(() => addDays(today, -365))

  const save = useGarminAction(() => {
    const entered = { api_key: key.trim(), key_expires_on: expires || null }
    if (replace) return replaceGarminKey(entered)
    return connectGarmin({ ...entered, since: range === 'recent' ? undefined : range === 'day' ? day : 'all', health })
  })

  const dayMissing = !replace && range === 'day' && !day
  const incomplete = !key.trim() || dayMissing

  function submit(e: FormEvent) {
    e.preventDefault()
    if (!incomplete && !save.isPending) save.mutate(undefined, { onSuccess: onDone })
  }

  return (
    <ModalShell
      onClose={onClose}
      className="max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] overflow-y-auto"
      ariaLabelledBy={`${ids}-title`}
    >
      <form onSubmit={submit} className="space-y-4">
        <ModalHeader titleId={`${ids}-title`} onClose={onClose}>
          {t(replace ? 'garminConnection.key.replaceTitle' : 'garminConnection.key.connectTitle')}
        </ModalHeader>

        <p className="text-sm text-neutral-600 dark:text-neutral-400">
          {t('garminConnection.key.howTo')}{' '}
          <a href={GARMIN_KEY_PAGE} target="_blank" rel="noopener noreferrer" className={LINK}>
            {t('garminConnection.key.page')}
          </a>
        </p>

        <div>
          <label htmlFor={`${ids}-key`} className={LABEL}>
            {t('garminConnection.key.label')}
          </label>
          <input
            id={`${ids}-key`}
            type="password"
            autoComplete="new-password"
            value={key}
            onChange={e => setKey(e.target.value)}
            className={FIELD}
          />
        </div>

        <div>
          <label htmlFor={`${ids}-expires`} className={LABEL}>
            {t('garminConnection.key.expires')}
          </label>
          <input
            id={`${ids}-expires`}
            type="date"
            value={expires}
            min={today}
            onChange={e => setExpires(e.target.value)}
            aria-describedby={`${ids}-expires-hint`}
            className={FIELD}
          />
          <p id={`${ids}-expires-hint`} className={`${HINT} mt-1`}>
            {t('garminConnection.key.expiresHint')}
          </p>
        </div>

        {!replace && (
          <div>
            <label htmlFor={`${ids}-range`} className={LABEL}>
              {t('garminConnection.since.label')}
            </label>
            <div className="grid gap-2 sm:grid-cols-2">
              <select
                id={`${ids}-range`}
                value={range}
                onChange={e => setRange(e.target.value as Range)}
                aria-describedby={`${ids}-range-hint`}
                className={FIELD}
              >
                <option value="all">{t('garminConnection.since.all')}</option>
                <option value="recent">{t('garminConnection.since.recent')}</option>
                <option value="day">{t('garminConnection.since.day')}</option>
              </select>
              {range === 'day' && (
                <input
                  type="date"
                  value={day}
                  min="1970-01-01"
                  max={today}
                  onChange={e => setDay(e.target.value)}
                  aria-label={t('garminConnection.since.day')}
                  className={FIELD}
                />
              )}
            </div>
            <p id={`${ids}-range-hint`} className={`${HINT} mt-1`}>
              {t('garminConnection.since.connectHint')}
            </p>
          </div>
        )}

        {!replace && (
          <div>
            <label className="flex cursor-pointer items-center gap-2 text-sm font-medium text-neutral-700 dark:text-neutral-300">
              <input
                type="checkbox"
                checked={health}
                onChange={e => setHealth(e.target.checked)}
                aria-describedby={`${ids}-health-hint`}
                className={CHECKBOX}
              />
              {t('garminConnection.health.connect.label')}
            </label>
            <p id={`${ids}-health-hint`} className={`${HINT} mt-1`}>
              {t('garminConnection.health.connect.hint')}
            </p>
          </div>
        )}

        <p className={HINT}>{t('garminConnection.key.terms')}</p>

        {save.error && (
          <p role="alert" className={ERROR}>
            {garminErrorLabel(save.error, t, timezone)}
          </p>
        )}

        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" onClick={onClose} className={SECONDARY}>
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={incomplete || save.isPending}
            className={`${PRIMARY} flex items-center gap-2`}
          >
            {save.isPending && <Spinner />}
            {t(replace ? 'garminConnection.key.replace' : 'garminConnection.connect')}
          </button>
        </div>
      </form>
    </ModalShell>
  )
}
