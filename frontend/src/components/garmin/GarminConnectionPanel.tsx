import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import type { GarminConnection, GarminFailure } from '@/api/garminConnection'
import { useUser } from '@/providers/UserProvider'
import { GarminFailures } from './GarminFailures'
import { GarminHealthOverview } from './GarminHealth'
import { GarminKeyDialog } from './GarminKeyDialog'
import { GarminSelectionDialog, type GarminDecisions } from './GarminSelectionDialog'
import { GarminSettings } from './GarminSettings'
import { GarminStatus } from './GarminStatus'
import { garminErrorLabel } from './garminLabels'
import { ERROR, HINT, LINK, PRIMARY, SECONDARY } from './styles'
import { useGarminConnection } from './useGarminConnection'

export type GarminDialog = 'connect' | 'key' | 'selection'

/**
 * The connection of the account to its Garmin account. The import page shows how
 * far the import is, the settings how it works.
 */
export function GarminConnectionPanel({ place }: { place: 'import' | 'settings' }) {
  const { t } = useTranslation()
  const { timezone } = useUser()
  const { connection, failures, running, isPending, error, refetch } = useGarminConnection()
  const [dialog, setDialog] = useState<GarminDialog | null>(null)
  // Stay until they are confirmed, also if the dialog closes or reads the list again.
  const [decisions, setDecisions] = useState<GarminDecisions>(new Map())

  return (
    <section className="space-y-4 rounded-xl border border-neutral-200 p-6 dark:border-neutral-800">
      {connection ? (
        <Connected place={place} connection={connection} failures={failures} running={running} onOpen={setDialog} />
      ) : connection === null ? (
        <>
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
            <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">
              {t(place === 'import' ? 'garminConnection.connectTitle' : 'garminConnection.title')}
            </h2>
            {place === 'import' && (
              <span className="rounded-full bg-accent-DEFAULT/10 px-2 py-0.5 text-xs font-medium text-accent-DEFAULT dark:bg-accent-DEFAULT/15">
                {t('garminConnection.recommended')}
              </span>
            )}
          </div>
          <p className="text-sm text-neutral-600 dark:text-neutral-400">{t('garminConnection.description')}</p>
          <button type="button" onClick={() => setDialog('connect')} className={PRIMARY}>
            {t('garminConnection.connect')}
          </button>
        </>
      ) : (
        <>
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100">{t('garminConnection.title')}</h2>
          {isPending ? (
            <p className={HINT}>{t('common.loading')}</p>
          ) : (
            <>
              <p role="alert" className={ERROR}>
                {garminErrorLabel(error, t, timezone)}
              </p>
              <button type="button" onClick={() => void refetch()} className={SECONDARY}>
                {t('common.retry')}
              </button>
            </>
          )}
        </>
      )}

      {(dialog === 'connect' || dialog === 'key') && (
        <GarminKeyDialog
          replace={dialog === 'key'}
          onDone={() => {
            if (dialog === 'connect') setDecisions(new Map())
            setDialog(dialog === 'connect' ? 'selection' : null)
          }}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog === 'selection' && (
        <GarminSelectionDialog
          decisions={decisions}
          onDecide={setDecisions}
          onNewKey={() => setDialog('key')}
          onClose={() => setDialog(null)}
        />
      )}
    </section>
  )
}

function Connected({
  place,
  connection,
  failures,
  running,
  onOpen,
}: {
  place: 'import' | 'settings'
  connection: GarminConnection
  failures: readonly GarminFailure[]
  running: boolean
  onOpen: (dialog: GarminDialog) => void
}) {
  const { t } = useTranslation()
  return (
    <>
      <GarminStatus connection={connection} running={running} onOpen={onOpen} />
      {place === 'import' ? (
        <>
          <GarminHealthOverview connection={connection} />
          {failures.length > 0 && <GarminFailures failures={failures} />}
          <p className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
            <Link to="/imports?view=history" className={LINK}>
              {t('garminConnection.history')}
            </Link>
            <Link to="/settings?tab=import" className={LINK}>
              {t('common.settings')}
            </Link>
          </p>
        </>
      ) : (
        <GarminSettings connection={connection} onOpen={onOpen} />
      )}
    </>
  )
}
