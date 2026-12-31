// Terms of use of the services and products behind the map templates and the
// weather maps, word for word as they were read last. When one of them changes:
// read the new text, correct the template and its `checked` day or the weather
// map, then replace the text here.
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

/** What the service of the weather maps says about each of them. It names 'none' as its fees. Read on 2026-12-31. */
export const WEATHER_TERMS: ServiceTerms = {
  fees: null,
  accessConstraints: 'https://www.dwd.de/copyright',
}

/**
 * What the pages say from the first to the last words here: the license, which
 * the service refers to, with the sources it names, and how the source has to be
 * named. Read on 2026-12-31.
 */
export const WEATHER_LICENSE = [
  {
    page: 'https://www.dwd.de/copyright',
    text: 'Der Inhalt der Webseiten des DWD ist urheberrechtlich geschützt. Sämtliche im Internetangebot (dwd.de.) des DWD veröffentlichten Inhalte (einschließlich, aber nicht beschränkt auf Texte, Grafiken, Bilder, Layouts etc.) unterliegen dem Schutz des Urheber- und Leistungsschutzrechts. Eine Weiterverwendung ist ausschließlich unter den Bedingungen der Creative-Commons-Lizenz BY 4.0 (CC BY 4.0) sowie unter Angabe einer ordnungsgemäßen Quellenkennzeichnung zulässig. Inhalte, an denen Rechte Dritter bestehen, sind entsprechend gekennzeichnet; deren Nutzung bedarf gegebenenfalls der vorherigen Zustimmung der jeweiligen Rechteinhaber. Bei Grafiken/Bildern ohne DWD -Logo und ohne Copyright-Angabe muss die Quelle abgeklärt werden. Ist der DWD als Quelle identifizierbar, muss ein Quellenvermerk angebracht werden. Grafiken/Bilder aus anderen Quellen können nur nach Anfrage und Freigabe durch die entsprechende Quelle genutzt werden. Alle frei zugänglichen Geodaten und Geodatendienste sowie die als hochwertige Datensätze / high value datasets (HVD) festgelegten Leistungen des DWD dürfen unter den Bedingungen der Lizenz Creative Commons BY 4.0 (CC BY 4.0) unter Beigabe eines Quellenvermerks weiterverwendet werden. Zu den Geodaten zählen alle bereitgestellten meteorologischen Wetter- und Klimainformationen mit Ortsbezug. Vorlagen und Erläuterungen für die Gestaltung der Quellenvermerke Der DWD verwendet unter anderem folgende Informationen Dritter zur Erstellung eigener Leistungen: Quellen für Geobasisdaten: Vermessungsverwaltungen der Länder und Bundesamt für Kartographie und Geodäsie (BKG) (http://www.bkg.bund.de) Quellen für Satellitendaten: Europäische Organisation für die Nutzung meteorologischer Satelliten (EUMETSAT) (http://www.eumetsat.int), National Oceanic and Atmospheric Administration (NOAA) (http://www.noaa.gov)',
  },
  {
    page: 'https://www.dwd.de/DE/service/rechtliche_hinweise/vorlagen_quellenangabe.html',
    text: 'Bei der Gestaltung der Quellenvermerke (gemäß § 7 DWD-Gesetz) sind nachfolgende Vorgaben zu beachten: Die Pflicht zur Einbindung eines Quellenvermerks gilt für die unveränderte Verwendung von Geodaten und anderen Leistungen des DWD. Auch bei Auszügen oder Änderung des Datenformats ist ein Quellenvermerk einzubinden. Eine Abbildung des DWD -Logos ist als Quellenvermerk ausreichend. Bei weitergehenden Veränderungen, Bearbeitungen, Neugestaltungen oder sonstigen Abwandlungen erwartet der DWD mindestens eine Nennung des DWD in zentralen Quellenverzeichnissen oder im Impressum. Veränderungshinweise können z. B. lauten: "Datenbasis: Deutscher Wetterdienst, Rasterdaten bildlich wiedergegeben", "Datenbasis: Deutscher Wetterdienst, Einzelwerte gemittelt" oder "Datenbasis: Deutscher Wetterdienst, eigene Elemente ergänzt". Wenn vom DWD ausgegebene amtliche Wetterwarnungen verändert werden, ist der beigegebene Quellvermerk zu löschen. Ein Quellenvermerk darf auf Webseiten des Deutschen Wetterdienstes verlinken. Der Quellenvermerk kann grafisch oder als Text erfolgen. Er ist unmittelbar an der verwendeten DWD -Information zu platzieren und wie folgt zu gestalten: In Textform: Quelle: Deutscher Wetterdienst',
  },
]

/**
 * The data policy of the operator of the satellites, as amended on 2025-11-25:
 * articles 4 to 6 also give the hourly images away under CC BY 4.0 and want the
 * operator to be named. `page` has to link to `document`, which shows the
 * current file. Read on 2026-12-31.
 */
export const SATELLITE_POLICY = {
  page: 'https://www.eumetsat.int/legal-framework/data-policy',
  document: 'https://www.eumetsat.int/media/45173',
  sha256: 'fa605bead16ae2c9ca4c821085978acc613bc1e9f52799048b2d85420ccda117',
}

/**
 * How the service describes the maps, by their key. The provider marks content
 * with rights of others, and the notes of the maps name the grid and the times.
 * The satellite image is given away as open data, see also SATELLITE_POLICY.
 */
export const WEATHER_DESCRIPTIONS: Record<string, string> = {
  dwd_satellite:
    'Satellitenbild METEOSAT (RGB) Europa gesamt, Bereitstellung alle 3 Stunden zu den Zeiten 00, 03, 06, 09, 12, 15, 18, 21 UTC, da Abgabe als "Opendata"-Daten',
  dwd_temperature_forecast:
    '2m Temperatur auf diversen Höhen über Grund in m (2, 50, 100, 150, 200, 250, 300, 350, 400, 450, 500) aus dem Modell ICON-EU mit einer räumlichen Auflösung von 0.0625° und einer stündlichen Auflösung, europaweite Abdeckung (ICON-EU Modellgebiet). Die Daten liegen für die Modellläufe 00, 06, 12, und 18 UTC für die Vorhersagezeitschritte vv+00 bis vv+120 vor.',
  dwd_rain_forecast:
    'Niederschlag am Boden aus dem Modell ICON-EU mit einer räumlichen Auflösung von 0.0625° und einer stündlichen Auflösung, mitteleuropäische Abdeckung (ICON-EU Modellgebiet). Die Daten liegen für die Modellläufe 00, 06, 12 und 18 UTC für die Vorhersagezeitschritte vv+1 bis vv+78 vor.',
  dwd_rain_radar: 'Deutsches Radarkomposit RV mit Analyse- und Vorhersagedaten',
  dwd_wind_forecast: 'Mittelwind in 10m über Grund aus ICON.',
}
