// Free space per file system of the geodata volumes, with what the
// installed geodata takes ("Speicher: 30 GB frei (…)").
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { GeoStorage } from '@/api/geodata'
import { formatBytes, volumeList } from './geodataLabels'

export default function StorageSummary({ storage }: { storage: GeoStorage | undefined }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  if (!storage || storage.filesystems.length === 0) return null

  const single = storage.filesystems.length === 1
  const lines = storage.filesystems.map(fs =>
    single
      ? t('geodata.storage.freeOneDrive', { free: formatBytes(fs.free_bytes), volumes: volumeList(fs.volumes) })
      : t('geodata.storage.freeOn', { free: formatBytes(fs.free_bytes), volumes: volumeList(fs.volumes) }),
  )

  return (
    <div className="text-xs text-neutral-600 dark:text-neutral-400 text-right">
      <p>
        <span className="font-medium text-neutral-700 dark:text-neutral-300">{t('geodata.storage.label')}</span>{' '}
        {lines.join(' · ')}{' '}
        <button
          type="button"
          className="underline underline-offset-2 cursor-pointer hover:text-neutral-800 dark:hover:text-neutral-200"
          aria-expanded={open}
          onClick={() => setOpen(o => !o)}
        >
          {open ? t('geodata.storage.hideDetails') : t('geodata.storage.showDetails')}
        </button>
      </p>
      {open && (
        <dl className="mt-2 inline-grid grid-cols-[auto_auto] gap-x-4 gap-y-0.5 text-left">
          {storage.kinds.map(k => (
            <div key={k.kind} className="contents">
              <dt>{t(`geodata.storage.kinds.${k.kind}`, { defaultValue: k.kind })}</dt>
              <dd className="tabular-nums">
                {t('geodata.storage.countSize', { count: k.count, size: formatBytes(k.bytes) })}
              </dd>
            </div>
          ))}
          <dt>{t('geodata.storage.sources')}</dt>
          <dd className="tabular-nums">
            {t('geodata.storage.countSize', { count: storage.sources.count, size: formatBytes(storage.sources.bytes) })}
          </dd>
          {storage.extracts && storage.extracts.count > 0 && (
            <>
              <dt>{t('geodata.storage.extracts')}</dt>
              <dd className="tabular-nums">
                {t('geodata.storage.countSize', {
                  count: storage.extracts.count,
                  size: formatBytes(storage.extracts.bytes),
                })}
              </dd>
            </>
          )}
          <dt>{t('geodata.storage.database')}</dt>
          <dd className="tabular-nums">{formatBytes(storage.database.osm_bytes)}</dd>
        </dl>
      )}
    </div>
  )
}
