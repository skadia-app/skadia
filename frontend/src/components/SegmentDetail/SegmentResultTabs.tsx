import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import type { SegmentTab } from '@/lib/segmentTabs'

interface SegmentResultTabsProps {
  /** The lists there are for this viewer on this segment, in their order. */
  tabs: readonly SegmentTab[]
  active: SegmentTab
  /** The number of rows of each list, as far as it is known. */
  counts: Partial<Record<SegmentTab, number>>
  onSelect: (tab: SegmentTab) => void
  /** The content of the active tab. */
  children: ReactNode
}

/** The lists of times of a segment. A single list has a heading instead of tabs. */
export function SegmentResultTabs({ tabs, active, counts, onSelect, children }: SegmentResultTabsProps) {
  const { t } = useTranslation()
  if (tabs.length < 2) {
    return (
      <section className="space-y-4">
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
          {t(`segmentDetail.tabs.${active}`)}
        </h2>
        {children}
      </section>
    )
  }
  return (
    <Tabs value={active} onValueChange={value => onSelect(value as SegmentTab)}>
      <TabsList
        aria-label={t('segmentDetail.tabs.label')}
        className="flex h-auto w-full justify-start gap-6 rounded-none border-b border-neutral-200 bg-transparent p-0 dark:border-neutral-800 dark:bg-transparent"
      >
        {tabs.map(tab => (
          <TabsTrigger
            key={tab}
            value={tab}
            className="-mb-px cursor-pointer rounded-none border-b-2 border-transparent px-1 py-2.5 text-base text-neutral-500 hover:text-neutral-900 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-0 data-[state=active]:border-accent-DEFAULT data-[state=active]:bg-transparent data-[state=active]:text-neutral-900 data-[state=active]:shadow-none max-lg:flex-1 dark:text-neutral-400 dark:hover:text-neutral-100 dark:focus-visible:ring-accent-DEFAULT dark:data-[state=active]:bg-transparent dark:data-[state=active]:text-neutral-100"
          >
            {t(`segmentDetail.tabs.${tab}`)}
            {counts[tab] !== undefined && (
              <span className="ml-1.5 text-sm font-normal tabular-nums text-neutral-500 dark:text-neutral-400">
                {counts[tab]}
              </span>
            )}
          </TabsTrigger>
        ))}
      </TabsList>
      <TabsContent
        value={active}
        className="mt-4 space-y-4 focus-visible:ring-accent-DEFAULT dark:focus-visible:ring-accent-DEFAULT"
      >
        {children}
      </TabsContent>
    </Tabs>
  )
}
