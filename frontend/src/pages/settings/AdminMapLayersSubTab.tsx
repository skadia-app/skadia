// Admin sub-tab "Karten-Layer": system map layers and their visibility. The
// tile server status and the offline map live in the Daten tab.
import { MapLayersAdminSection } from '@/components/admin/MapLayersAdminSection'
import { SystemLayerVisibilityAdminSection } from '@/components/admin/SystemLayerVisibilityAdminSection'
import { WeatherSourcesSection } from '@/components/admin/WeatherSourcesSection'

export default function AdminMapLayersSubTab() {
  return (
    <div className="space-y-6">
      <MapLayersAdminSection />
      <SystemLayerVisibilityAdminSection />
      <WeatherSourcesSection />
    </div>
  )
}
