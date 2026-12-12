import { describe, it } from 'vitest'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'
import { trackPoiPopupHtml } from '../trackSummitLayer'

const fmt = { formatElevation: (m: number) => `${m} m`, formatDistanceCompact: (m: number) => `${m} m` }

describe('trackPoiPopupHtml', () => {
  it('shows a POI name and kind from map data with markup as text', () => {
    expectMarkupNameAsText(trackPoiPopupHtml({ name: MARKUP_NAME, label: 'Summit', eleM: 1000 }, fmt))
    expectMarkupNameAsText(trackPoiPopupHtml({ name: 'Example peak', label: MARKUP_NAME, distM: 50 }, fmt))
  })
})
