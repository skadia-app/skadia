// Made-up map services for tests.

interface WmsParts {
  service?: string
  formats?: string[]
  /** Address for images as the service names it. */
  images?: string
  layers: string
}

const request = (formats: string[], images: string | undefined) => `
  <Request><GetMap>
    ${formats.map(format => `<Format>${format}</Format>`).join('')}
    ${images ? `<DCPType><HTTP><Get><OnlineResource xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="${images}"/></Get></HTTP></DCPType>` : ''}
  </GetMap></Request>`

/** Capabilities of version 1.3.0. */
export function wms130({ service = '', formats = ['image/png', 'image/jpeg'], images, layers }: WmsParts): string {
  return `<?xml version="1.0" encoding="UTF-8"?>
<WMS_Capabilities version="1.3.0" xmlns="http://www.opengis.net/wms">
  <Service><Name>WMS</Name><Title>Karten von Beispielland</Title>${service}</Service>
  <Capability>${request(formats, images)}${layers}</Capability>
</WMS_Capabilities>`
}

/** Capabilities of version 1.1.1, which has a document type and no namespace. */
export function wms111({ service = '', formats = ['image/png', 'image/jpeg'], images, layers }: WmsParts): string {
  return `<?xml version='1.0' encoding="UTF-8" standalone="no" ?>
<!DOCTYPE WMT_MS_Capabilities SYSTEM "http://schemas.opengis.net/wms/1.1.1/WMS_MS_Capabilities.dtd" [
 <!ELEMENT VendorSpecificCapabilities EMPTY>
]>
<WMT_MS_Capabilities version="1.1.1">
  <Service><Name>OGC:WMS</Name><Title>Old maps</Title>${service}</Service>
  <Capability>${request(formats, images)}${layers}</Capability>
</WMT_MS_Capabilities>`
}
