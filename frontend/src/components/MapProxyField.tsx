import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayer } from '@/api/mapLayers'
import ConfirmModal from '@/components/ConfirmModal'
import type { MapLayerForm } from '@/lib/mapLayerForm'

interface MapProxyFieldProps {
  id: string
  form: Pick<MapLayerForm, 'proxy_through_backend'>
  /** Whose map it is: for own maps every server has to be opened first. */
  scope: MapLayer['scope']
  /** Id of the text that says why the choice cannot be changed. */
  fixedHint?: string
  /** A key for the map server is stored. It is lost when the browser loads the tiles. */
  hasSecret?: boolean
  onChange: (update: Pick<MapLayerForm, 'proxy_through_backend'>) => void
}

/** Choice of a map layer form whether the browser or the Skadia server loads the tiles. */
export default function MapProxyField({ id, form, scope, fixedHint, hasSecret = false, onChange }: MapProxyFieldProps) {
  const { t } = useTranslation()
  const [asking, setAsking] = useState(false)
  const variable = 'MAP_PROXY_ALLOWED_ENDPOINTS'
  return (
    <div className="space-y-1">
      <label className="flex items-center gap-2 cursor-pointer has-disabled:cursor-default has-disabled:opacity-50">
        <input
          type="checkbox"
          checked={form.proxy_through_backend}
          onChange={e => {
            if (hasSecret && !e.target.checked) setAsking(true)
            else onChange({ proxy_through_backend: e.target.checked })
          }}
          disabled={fixedHint !== undefined}
          aria-describedby={fixedHint ?? `${id}-hint`}
          className="h-4 w-4 rounded border-neutral-300 accent-accent-DEFAULT"
        />
        <span className="text-sm text-neutral-700 dark:text-neutral-300">{t('mapLayers.proxy.label')}</span>
      </label>
      {fixedHint === undefined && (
        <p id={`${id}-hint`} className="text-xs text-neutral-500 dark:text-neutral-400">
          {scope === 'user' ? t('mapLayers.proxy.hintOwn', { variable }) : t('mapLayers.proxy.hint', { variable })}
        </p>
      )}
      {asking && (
        <ConfirmModal
          title={t('mapLayers.secret.proxyOffTitle')}
          message={t('mapLayers.secret.proxyOffMessage')}
          confirmLabel={t('mapLayers.secret.proxyOffConfirm')}
          onConfirm={() => {
            setAsking(false)
            onChange({ proxy_through_backend: false })
          }}
          onClose={() => setAsking(false)}
        />
      )}
    </div>
  )
}
