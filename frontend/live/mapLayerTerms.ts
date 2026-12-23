// Terms of use of the services and products behind the map templates, word for
// word as they were read last. When one of them changes: read the new text,
// correct the template and its `checked` day, then replace the text here.
interface ServiceTerms {
  fees: string | null
  accessConstraints: string | null
}

/** What each map service says about itself, by its address. */
export const SERVICE_TERMS: Record<string, ServiceTerms> = {
  'https://geoservices.bayern.de/od/wms/atkis/v1/freizeitwege': {
    fees: 'kostenfrei',
    accessConstraints: 'CC BY 4.0 vgl. https://creativecommons.org/licenses/by/4.0/deed.de',
  },
  'https://geoservices.bayern.de/od/wms/dgm/v1/relief': {
    fees: 'kostenfrei',
    accessConstraints: 'CC BY 4.0 vgl. https://creativecommons.org/licenses/by/4.0/deed.de',
  },
  'https://www.lfu.bayern.de/gdi/wms/geologie/georisiken': {
    fees: 'Creative Commons Namensnennung 4.0 International (CC BY 4.0); Datenquelle: Bayerisches Landesamt für Umwelt, www.lfu.bayern.de',
    accessConstraints: 'Es gelten keine Zugriffsbeschränkungen',
  },
  'https://www.lfu.bayern.de/gdi/wms/natur/schutzgebiete': {
    fees: 'Der Datensatz/Dienst steht unter der Lizenz: Creative Commons Namensnennung 4.0 International (CC BY 4.0). Die Namensnennung des Bayerischen Landesamtes für Umwelt als Rechteinhaber hat in folgender Weise zu erfolgen: "Datenquelle: Bayerisches Landesamt für Umwelt, www.lfu.bayern.de".',
    accessConstraints:
      'Es gelten keine Zugriffsbeschränkungen. Rechtsverbindliche Schutzgebietsgrenzen sind bei der jeweils zuständigen Naturschutzbehörde einzusehen. Die hier angegebenen Flächenangaben sind digital berechnet und können von der jeweiligen Verordnungsfläche abweichen.',
  },
  'https://www.lfu.bayern.de/gdi/wms/wasser/lawinenkataster': {
    fees: 'Creative Commons Namensnennung 4.0 International (CC BY 4.0); Datenquelle: Bayerisches Landesamt für Umwelt',
    accessConstraints: 'Es gelten keine Zugriffsbeschränkungen.',
  },
}

/** License of every product in the catalog of the surveying office that a template uses. */
export const PRODUCT_LICENSE = 'CC BY 4.0|https://creativecommons.org/licenses/by/4.0/deed.de'
