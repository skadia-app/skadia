import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayer } from '@/api/mapLayers'
import { NO_DICTATION } from '@/lib/dictation/textField'
import { addressToSave, type MapLayerForm, type SecretProblem, usesSecret } from '@/lib/mapLayerForm'
import { hasSecretPlaceholder, tileServers } from '@/lib/tileTemplate'
import { cn } from '@/lib/utils'

const INPUT =
  'w-full min-w-0 rounded-md border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-800 text-neutral-900 dark:text-neutral-100 px-3 py-1.5 text-sm focus:outline-none focus:ring-1 focus:ring-accent-DEFAULT disabled:opacity-50'
const LABEL = 'block text-sm font-medium text-neutral-700 dark:text-neutral-300'
const HINT = 'text-xs text-neutral-500 dark:text-neutral-400'
const WARNING = 'text-xs text-amber-700 dark:text-amber-300'
const ERROR = 'text-xs text-red-500 dark:text-red-400'

interface MapSecretFieldProps {
  /** Start of the element ids. */
  id: string
  form: MapLayerForm
  /** The layer as it is stored; null for a new one. */
  stored: Pick<MapLayer, 'has_secret' | 'url_template'> | null
  problem: SecretProblem | null
  onChange: (update: Partial<Pick<MapLayerForm, 'auth_header' | 'auth_secret'>>) => void
}

/**
 * The key a map server asks for, in a map layer form. Only the Skadia server can
 * send it, so there is nothing to enter while the browser loads the tiles. The
 * stored key is never shown: an empty field keeps it.
 */
export default function MapSecretField({ id, form, stored, problem, onChange }: MapSecretFieldProps) {
  const { t } = useTranslation()
  // An unfinished key is not reported as wrong before the field was left.
  const [left, setLeft] = useState(false)
  // The field for the header does not vanish while somebody empties it.
  const [editsHeader, setEditsHeader] = useState(false)
  const hasKey = stored?.has_secret ?? false
  const used = usesSecret(form, stored?.url_template)
  const address = addressToSave(form, stored?.url_template).template
  const dropped = hasKey && !used && <p className={WARNING}>{t('mapLayers.secret.dropHint')}</p>
  if (form.source_kind !== 'raster_tiles' || !form.proxy_through_backend) return <div role="status">{dropped}</div>
  const removes = form.auth_secret === null
  const inHeader = form.auth_header.trim() !== ''
  const keyServers = tileServers(stored?.url_template ?? '')
  const otherServer = hasKey && tileServers(address).some(server => !keyServers.includes(server))
  const ambiguous = problem === 'auth_ambiguous'
  const keyProblem = ambiguous ? null : problem
  return (
    <div className="space-y-3">
      {(inHeader || editsHeader || !hasSecretPlaceholder(address)) && (
        <div className="space-y-1">
          <label htmlFor={`${id}-header`} className={LABEL}>
            {t('mapLayers.secret.header')}
          </label>
          <input
            id={`${id}-header`}
            type="text"
            value={form.auth_header}
            onChange={e => onChange({ auth_header: e.target.value })}
            onFocus={() => setEditsHeader(true)}
            onBlur={() => setEditsHeader(false)}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            {...NO_DICTATION}
            aria-invalid={ambiguous}
            aria-describedby={`${id}-header-hint ${id}-header-problem`}
            className={INPUT}
          />
          <p id={`${id}-header-hint`} className={HINT}>
            {t('mapLayers.secret.headerHint')}
          </p>
          <p id={`${id}-header-problem`} role="status" className={cn('empty:hidden', ERROR)}>
            {ambiguous && t('mapLayers.saveErrors.auth_ambiguous')}
          </p>
        </div>
      )}
      {used && (
        <div className="space-y-1">
          <label htmlFor={`${id}-key`} className={LABEL}>
            {t('mapLayers.secret.key')}
          </label>
          <div className="flex gap-2">
            <input
              id={`${id}-key`}
              type="password"
              // Keeps the browser from filling in the password of the account.
              autoComplete="new-password"
              value={form.auth_secret ?? ''}
              onChange={e => onChange({ auth_secret: e.target.value })}
              onBlur={() => setLeft(true)}
              disabled={removes}
              placeholder={hasKey ? t('mapLayers.secret.stored') : undefined}
              aria-invalid={keyProblem !== null && left}
              aria-describedby={`${id}-key-hint ${id}-key-problem`}
              className={INPUT}
            />
            {hasKey && (
              <button
                type="button"
                onClick={() => onChange({ auth_secret: removes ? '' : null })}
                className="cursor-pointer whitespace-nowrap rounded-lg border border-neutral-300 dark:border-neutral-600 px-3 py-1.5 text-xs font-medium text-neutral-700 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors"
              >
                {removes ? t('mapLayers.secret.undoRemove') : t('mapLayers.secret.remove')}
              </button>
            )}
          </div>
          <div id={`${id}-key-hint`} className={HINT}>
            {!removes && (
              <>
                {hasKey && !otherServer && <p>{t('mapLayers.secret.keepHint')}</p>}
                <p>{t('mapLayers.secret.keyHint')}</p>
                <p>{inHeader ? t('mapLayers.secret.bearerHint') : t('mapLayers.secret.addressHint')}</p>
              </>
            )}
          </div>
          <div id={`${id}-key-problem`} role="status">
            {removes && <p className={WARNING}>{t('mapLayers.secret.removeHint')}</p>}
            {keyProblem && <p className={left ? ERROR : HINT}>{t(`mapLayers.saveErrors.${keyProblem}`)}</p>}
            {otherServer && form.auth_secret === '' && (
              <p className={WARNING}>{t('mapLayers.saveErrors.secret_required_for_new_host')}</p>
            )}
            {!removes && address.toLowerCase().startsWith('http:') && (
              <p className={WARNING}>{t('mapLayers.secret.plainHttpHint')}</p>
            )}
            {/* The API takes such a layer only while it is turned off. */}
            {!hasKey && !keyProblem && form.auth_secret === '' && (
              <p className={HINT}>{t('mapLayers.secret.offHint')}</p>
            )}
          </div>
        </div>
      )}
      <div role="status" className="empty:hidden">
        {dropped}
      </div>
    </div>
  )
}
