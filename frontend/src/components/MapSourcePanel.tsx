import { type ReactNode, useCallback, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { MapLayerForm } from '@/lib/mapLayerForm'

/** `note` stays below the section until the address is changed. */
export type FillForm = (filled: MapLayerForm<'raster_tiles'>, note?: ReactNode) => void

interface MapSourcePanelProps {
  title: string
  form: MapLayerForm
  onChange: (update: MapLayerForm<'raster_tiles'>) => void
  /** `fill` stays the same function. */
  children: (fill: FillForm) => ReactNode
}

/** A section to open in the form of a new layer that fills in the other fields and then closes. */
export default function MapSourcePanel({ title, form, onChange, children }: MapSourcePanelProps) {
  const { t } = useTranslation()
  /** The address that was filled in. After the form is changed the note about it is gone. */
  const [applied, setApplied] = useState<{ address: string; note?: ReactNode } | null>(null)
  const change = useRef(onChange)
  change.current = onChange
  const details = useRef<HTMLDetailsElement>(null)
  const summary = useRef<HTMLElement>(null)

  const fill = useCallback<FillForm>((filled, note) => {
    change.current(filled)
    setApplied({ address: filled.url_template, note })
    if (details.current) details.current.open = false
    summary.current?.focus()
  }, [])
  const shown = applied?.address === form.url_template ? applied : null

  return (
    <div className="space-y-1">
      <details ref={details}>
        <summary ref={summary} className="text-sm font-medium text-neutral-700 dark:text-neutral-300 cursor-pointer">
          {title}
        </summary>
        <div className="mt-2 space-y-3 rounded-lg border border-neutral-200 dark:border-neutral-700 p-3">
          {children(fill)}
        </div>
      </details>
      <p role="status" className="empty:mb-0 text-xs text-neutral-500 dark:text-neutral-400">
        {shown && t('mapSource.applied', { test: t('mapLayers.address.test') })}
      </p>
      {shown?.note}
    </div>
  )
}
