import { Gauge, Shield, SlidersHorizontal } from 'lucide-react'
import { Link } from 'react-router-dom'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useOpenValueReviewCount } from '@/hooks/useOpenValueReviewCount'
import { useUser } from '@/providers/UserProvider'
import { VALUE_CHECK_SCOPE } from '@/lib/reprocessScopes'
import { featureAvailable, featureConfigured, type CapabilityKey } from '@/lib/deploymentCapabilities'

const sections = [
  {
    to: '/workshop/profile',
    titleKey: 'profileTitle',
    descriptionKey: 'profileDescription',
    icon: ProfileIcon,
  },
  {
    to: '/gear',
    titleKey: 'gearTitle',
    descriptionKey: 'gearDescription',
    icon: GearIcon,
  },
  {
    to: '/workshop/tags',
    titleKey: 'tagsTitle',
    descriptionKey: 'tagsDescription',
    icon: TagIcon,
  },
  {
    to: '/workshop/rules',
    titleKey: 'rulesTitle',
    descriptionKey: 'rulesDescription',
    icon: RulesIcon,
  },
  {
    to: '/workshop/reprocess',
    titleKey: 'reprocessTitle',
    descriptionKey: 'reprocessDescription',
    icon: ReprocessIcon,
  },
  {
    to: '/workshop/tasks',
    titleKey: 'tasksTitle',
    descriptionKey: 'tasksDescription',
    icon: TasksIcon,
  },
  {
    // The value check runs from the reprocess page (preview first); the open
    // findings themselves are in the activity list, linked from there.
    to: `/workshop/reprocess?scope=${VALUE_CHECK_SCOPE}`,
    titleKey: 'valuesTitle',
    descriptionKey: 'valuesDescription',
    icon: ValuesIcon,
    showsOpenValueReviews: true,
  },
  {
    to: '/workshop/document-review',
    titleKey: 'documentReviewTitle',
    descriptionKey: 'documentReviewDescription',
    icon: DocumentIcon,
    requiredCapability: 'document_ml',
    disabledWhenUnavailable: true,
    showWhenUnconfigured: true,
  },
  {
    to: '/workshop/fusion',
    titleKey: 'fusionTitle',
    descriptionKey: 'fusionDescription',
    icon: FusionIcon,
  },
  {
    to: '/imports?view=review',
    titleKey: 'reviewTitle',
    descriptionKey: 'reviewDescription',
    icon: PhotoIcon,
  },
  {
    to: '/settings',
    titleKey: 'settingsTitle',
    descriptionKey: 'settingsDescription',
    icon: SettingsIcon,
  },
  {
    to: '/settings?tab=admin',
    titleKey: 'adminTitle',
    descriptionKey: 'adminDescription',
    icon: AdminIcon,
    adminOnly: true,
  },
] satisfies Array<{
  to: string
  titleKey: string
  descriptionKey: string
  icon: () => ReactNode
  requiredCapability?: CapabilityKey
  disabledWhenUnavailable?: boolean
  showWhenUnconfigured?: boolean
  /** Adds the number of activities with an open value review entry. */
  showsOpenValueReviews?: boolean
  adminOnly?: boolean
}>

export default function WorkshopPage() {
  const { t } = useTranslation()
  const { isAdmin } = useUser()
  const { data: capabilities } = useCapabilities()
  const { count: openValueReviews } = useOpenValueReviewCount()
  const visibleSections = sections
    .map(section => {
      if (section.adminOnly && !isAdmin) {
        return null
      }
      if (!section.requiredCapability) {
        return { ...section, disabled: false }
      }
      const configured = featureConfigured(capabilities, section.requiredCapability)
      const available = featureAvailable(capabilities, section.requiredCapability)
      if (!configured) {
        return section.showWhenUnconfigured ? { ...section, disabled: true } : null
      }
      if (!available && !section.disabledWhenUnavailable) {
        return null
      }
      return { ...section, disabled: !available }
    })
    .filter((section): section is NonNullable<typeof section> => section !== null)

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-2xl font-semibold text-neutral-900 dark:text-neutral-100">
          {t('workshopOperations.workshop.title')}
        </h1>
        <p className="text-sm text-neutral-500 dark:text-neutral-400 mt-1">
          {t('workshopOperations.workshop.description')}
        </p>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
        {visibleSections.map(({ to, titleKey, descriptionKey, icon: Icon, disabled, showsOpenValueReviews }) => {
          const title = t(`workshopOperations.workshop.sections.${titleKey}`)
          const description = t(`workshopOperations.workshop.sections.${descriptionKey}`)
          const content = (
            <>
              <div className="flex items-center gap-3">
                <div className="flex items-center justify-center w-9 h-9 rounded-lg bg-accent-100 dark:bg-accent-100/20 text-accent-DEFAULT">
                  <Icon />
                </div>
                <h2 className="text-base font-medium text-neutral-900 dark:text-neutral-100 group-hover:text-accent-DEFAULT transition-colors">
                  {title}
                </h2>
              </div>
              <p className="text-sm text-neutral-500 dark:text-neutral-400">{description}</p>
              {showsOpenValueReviews && openValueReviews != null && (
                <p className="text-sm font-medium text-neutral-700 dark:text-neutral-300">
                  {openValueReviews > 0
                    ? t('workshopOperations.workshop.sections.valuesOpen', { count: openValueReviews })
                    : t('workshopOperations.workshop.sections.valuesNone')}
                </p>
              )}
            </>
          )
          if (disabled) {
            return (
              <div
                key={title}
                className="rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-3 opacity-60"
                aria-disabled="true"
              >
                {content}
              </div>
            )
          }
          return (
            <Link
              key={title}
              to={to}
              className="group rounded-xl border border-neutral-200 dark:border-neutral-800 p-5 space-y-3
                         hover:border-accent-400 dark:hover:border-accent-600 hover:shadow-sm transition-all"
            >
              {content}
            </Link>
          )
        })}
      </div>
    </div>
  )
}

function ValuesIcon() {
  return <Gauge className="w-5 h-5" aria-hidden="true" />
}

function SettingsIcon() {
  return <SlidersHorizontal className="w-5 h-5" aria-hidden="true" />
}

function AdminIcon() {
  return <Shield className="w-5 h-5" aria-hidden="true" />
}

function ProfileIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M20 21v-2a4 4 0 00-4-4H8a4 4 0 00-4 4v2" />
      <circle cx="12" cy="7" r="4" />
    </svg>
  )
}

function GearIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.65 1.65 0 00.33 1.82l.06.06a2 2 0 010 2.83 2 2 0 01-2.83 0l-.06-.06a1.65 1.65 0 00-1.82-.33 1.65 1.65 0 00-1 1.51V21a2 2 0 01-4 0v-.09A1.65 1.65 0 009 19.4a1.65 1.65 0 00-1.82.33l-.06.06a2 2 0 01-2.83 0 2 2 0 010-2.83l.06-.06A1.65 1.65 0 004.68 15a1.65 1.65 0 00-1.51-1H3a2 2 0 010-4h.09A1.65 1.65 0 004.6 9a1.65 1.65 0 00-.33-1.82l-.06-.06a2 2 0 012.83-2.83l.06.06A1.65 1.65 0 009 4.68a1.65 1.65 0 001-1.51V3a2 2 0 014 0v.09a1.65 1.65 0 001 1.51 1.65 1.65 0 001.82-.33l.06-.06a2 2 0 012.83 2.83l-.06.06A1.65 1.65 0 0019.4 9a1.65 1.65 0 001.51 1H21a2 2 0 010 4h-.09a1.65 1.65 0 00-1.51 1z" />
    </svg>
  )
}

function TagIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M20.59 13.41l-7.17 7.17a2 2 0 01-2.83 0L2 12V2h10l8.59 8.59a2 2 0 010 2.82z" />
      <line x1="7" y1="7" x2="7.01" y2="7" />
    </svg>
  )
}

function RulesIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M4 4h16v4H4zM4 12h8v4H4zM4 20h12v0H4" />
      <polyline points="20 16 16 20 14 18" />
    </svg>
  )
}

function ReprocessIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M21.5 2v6h-6M2.5 22v-6h6" />
      <path d="M2.5 11.5a10 10 0 0118.4-4.5M21.5 12.5a10 10 0 01-18.4 4.5" />
    </svg>
  )
}

function TasksIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <rect x="3" y="4" width="18" height="18" rx="2" ry="2" />
      <line x1="16" y1="2" x2="16" y2="6" />
      <line x1="8" y1="2" x2="8" y2="6" />
      <line x1="3" y1="10" x2="21" y2="10" />
      <polyline points="9 16 11 18 15 14" />
    </svg>
  )
}

function FusionIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M18 6c0 6-6 6-6 12" />
      <path d="M6 6c0 6 6 6 6 12" />
      <circle cx="18" cy="6" r="3" />
      <circle cx="6" cy="6" r="3" />
      <circle cx="12" cy="18" r="3" />
    </svg>
  )
}

function DocumentIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <path d="M14 2H6a2 2 0 00-2 2v16a2 2 0 002 2h12a2 2 0 002-2V8z" />
      <polyline points="14 2 14 8 20 8" />
      <line x1="16" y1="13" x2="8" y2="13" />
      <line x1="16" y1="17" x2="8" y2="17" />
      <polyline points="10 9 9 9 8 9" />
    </svg>
  )
}

function PhotoIcon() {
  return (
    <svg
      className="w-5 h-5"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <rect x="3" y="3" width="18" height="18" rx="2" ry="2" />
      <circle cx="8.5" cy="8.5" r="1.5" />
      <polyline points="21 15 16 10 5 21" />
    </svg>
  )
}
