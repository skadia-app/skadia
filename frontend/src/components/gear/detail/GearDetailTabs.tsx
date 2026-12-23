import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearTypeAttributes, gearTypeScope } from '@/lib/gearSchemaHelpers'
import type { Gear, GearCosts, GearDefaultSportPredicate } from '@/api/types'
import { Tabs, TabsList, TabsTrigger, TabsContent } from '@/components/ui/tabs'
import GearGeometryTab from '@/components/gear/GearGeometryTab'
import GearSportsTab from '@/components/gear/GearSportsTab'
import GearComponentsTab from '@/components/gear/GearComponentsTab'
import GearWearTab from '@/components/gear/GearWearTab'
import GearDataTab from './GearDataTab'
import ComponentsList from './ComponentsList'
import BikeSetupsSection from './BikeSetupsSection'
import ChainRotationSection from './ChainRotationSection'

const TABS = ['stammdaten', 'geometry', 'sports', 'components', 'setups', 'wear'] as const

interface GearDetailTabsProps {
  gear: Gear
  costSummary: GearCosts | null
  onSportsSave: (predicates: GearDefaultSportPredicate[]) => void
}

export default function GearDetailTabs({ gear, costSummary, onSportsSave }: GearDetailTabsProps) {
  const { t } = useTranslation()
  const [searchParams, setSearchParams] = useSearchParams()

  // Workshop addresses name the overview and its sections; they open the matching original tab.
  const section = searchParams.get('section')
  const requestedTab = searchParams.get('tab')
  const rawTab = !requestedTab || requestedTab === 'overview' ? section : requestedTab
  const activeTab = TABS.find(tab => tab === rawTab) ?? 'stammdaten'
  const focusComponentId = searchParams.get('component')
  const schema = getActiveSchema()
  const attrs = gearTypeAttributes(schema, gear.type)
  const hasGeometry = attrs.some(a => a.valueType === 'geometry' && a.subfields && a.subfields.length > 0)
  const isBike = gearTypeScope(schema, gear.type, gear.scope) === 'bike'
  const components = gear.components ?? []
  const hasComponentHierarchy = components.some(component => component.parent_component_id)
  const displayedTab =
    activeTab === 'setups' && !isBike
      ? 'components'
      : activeTab === 'geometry' && !hasGeometry
        ? 'stammdaten'
        : activeTab

  function switchTab(tab: string) {
    setSearchParams(prev => {
      const next = new URLSearchParams(prev)
      if (tab === 'stammdaten') {
        next.delete('tab')
      } else {
        next.set('tab', tab)
      }
      return next
    })
  }

  return (
    <Tabs value={displayedTab} onValueChange={switchTab}>
      <TabsList className="flex-wrap h-auto">
        <TabsTrigger value="stammdaten">{t('gearPages.detail.tabs.data')}</TabsTrigger>
        {hasGeometry && <TabsTrigger value="geometry">{t('gearPages.detail.tabs.geometry')}</TabsTrigger>}
        <TabsTrigger value="sports">{t('gearPages.detail.tabs.sports')}</TabsTrigger>
        <TabsTrigger value="components">{t('gearPages.components.title')}</TabsTrigger>
        {isBike && <TabsTrigger value="setups">{t('gearPages.setups.title')}</TabsTrigger>}
        <TabsTrigger value="wear">{t('gearPages.detail.tabs.wear')}</TabsTrigger>
      </TabsList>

      <TabsContent value="stammdaten" className="space-y-6">
        <GearDataTab gear={gear} costSummary={costSummary} />
      </TabsContent>

      {/* Geometry tab: schema-driven subfield editor */}
      {hasGeometry && (
        <TabsContent value="geometry">
          <GearGeometryTab item={gear} schema={schema} onChange={() => {}} />
        </TabsContent>
      )}

      {/* Sport tab — applicable_sport_predicates editor */}
      <TabsContent value="sports">
        <GearSportsTab item={gear} onSave={onSportsSave} />
      </TabsContent>

      {/* Components tab: editable component list first.
          The read-only hierarchy is only useful when parent-child links exist. */}
      <TabsContent value="components" className="space-y-6">
        <section data-testid="components-crud">
          <ComponentsList
            gearId={gear.id}
            gearType={gear.type}
            currency={gear.currency}
            components={components}
            focusComponentId={focusComponentId}
          />
        </section>
        {hasComponentHierarchy && (
          <section data-testid="components-hierarchy">
            <h3 className="text-sm font-medium text-neutral-500 dark:text-neutral-400 mb-2 uppercase tracking-wide">
              {t('gearPages.components.hierarchy')}
            </h3>
            <GearComponentsTab components={components} />
          </section>
        )}
      </TabsContent>

      {isBike && (
        <TabsContent value="setups">
          <BikeSetupsSection gearId={gear.id} />
        </TabsContent>
      )}

      <TabsContent value="wear" className="space-y-6">
        {isBike && <ChainRotationSection gearId={gear.id} components={components} />}
        <GearWearTab item={gear} />
      </TabsContent>
    </Tabs>
  )
}
