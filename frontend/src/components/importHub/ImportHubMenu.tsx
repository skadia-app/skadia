import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronRightIcon, FolderIcon, PencilIcon } from './icons'

function MenuSection({ icon, title, children }: { icon: ReactNode; title: string; children: ReactNode }) {
  return (
    <>
      <div className="h-px bg-neutral-100 dark:bg-neutral-800" />
      <div className="space-y-2">
        <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-neutral-400 dark:text-neutral-500">
          {icon}
          {title}
        </div>
        {children}
      </div>
    </>
  )
}

function MenuAction({ icon, children, onClick }: { icon: ReactNode; children: ReactNode; onClick: () => void }) {
  return (
    <button
      onClick={onClick}
      className="cursor-pointer w-full flex items-center gap-3 rounded-lg px-3 py-2.5 text-sm text-left text-neutral-700 dark:text-neutral-300 hover:bg-neutral-50 dark:hover:bg-neutral-800 transition-colors group"
    >
      {icon}
      {children}
      <ChevronRightIcon className="w-3.5 h-3.5 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
    </button>
  )
}

const IMPORTERS = [
  { source: 'garmin', name: 'Garmin Connect', badge: 'G', color: 'bg-[#007CC0]' },
  { source: 'strava', name: 'Strava', badge: 'S', color: 'bg-[#FC4C02]' },
  { source: 'komoot', name: 'Komoot', badge: 'K', color: 'bg-[#6AA127]' },
]

export function ImportHubMenu({
  hotfolderEnabled,
  onNavigate,
}: {
  hotfolderEnabled: boolean | null
  onNavigate: (path: string) => void
}) {
  const { t } = useTranslation()
  const hotfolderColor =
    hotfolderEnabled === null
      ? 'bg-neutral-300 dark:bg-neutral-600'
      : hotfolderEnabled
        ? 'bg-emerald-500'
        : 'bg-neutral-400 dark:bg-neutral-600'
  const hotfolderLabel =
    hotfolderEnabled === null
      ? 'importHub.loading'
      : hotfolderEnabled
        ? 'importHub.hotfolderActive'
        : 'importHub.hotfolderInactive'
  return (
    <>
      <MenuSection icon={<PencilIcon className="w-3.5 h-3.5" />} title={t('importHub.manualActivity')}>
        <MenuAction
          onClick={() => onNavigate('/activities/manual')}
          icon={
            <PencilIcon className="w-5 h-5 shrink-0 text-neutral-400 group-hover:text-neutral-600 dark:group-hover:text-neutral-200 transition-colors" />
          }
        >
          <span className="flex-1 font-medium">{t('importHub.createManualActivity')}</span>
        </MenuAction>
      </MenuSection>
      <MenuSection
        title={t('importHub.bulkImporter')}
        icon={
          <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth="2">
            <path
              strokeLinecap="round"
              strokeLinejoin="round"
              d="M4 16v1a2 2 0 002 2h12a2 2 0 002-2v-1M8 12l4-4 4 4M12 8v8"
            />
          </svg>
        }
      >
        {IMPORTERS.map(importer => (
          <MenuAction
            key={importer.source}
            onClick={() => onNavigate(`/imports?source=${importer.source}`)}
            icon={
              <span
                className={`inline-flex items-center justify-center w-5 h-5 rounded ${importer.color} text-white text-[10px] font-bold shrink-0 select-none`}
              >
                {importer.badge}
              </span>
            }
          >
            <span className="flex-1 font-medium">{importer.name}</span>
          </MenuAction>
        ))}
      </MenuSection>
      <MenuSection icon={<FolderIcon className="w-3.5 h-3.5" />} title={t('importHub.hotfolderLabel')}>
        <MenuAction
          onClick={() => onNavigate('/settings')}
          icon={
            <span className="shrink-0">
              <span className={`w-2 h-2 rounded-full ${hotfolderColor} inline-block`} />
            </span>
          }
        >
          <span className="flex-1">{t(hotfolderLabel)}</span>
        </MenuAction>
      </MenuSection>
    </>
  )
}
