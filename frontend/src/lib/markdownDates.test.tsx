import { render } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import MarkdownContent from '@/components/MarkdownContent'
import { markdownDates } from '@/lib/markdownDates'

const shown = (text: string, { locale = 'de-DE', streaming = false } = {}) =>
  render(
    <MarkdownContent locale={locale} streaming={streaming}>
      {text}
    </MarkdownContent>,
  ).container

describe('dates in rendered Markdown', () => {
  it.each([
    ['de-DE', '06.12.2026'],
    ['en-US', '12/06/2026'],
    ['fr-FR', '06/12/2026'],
  ])('follow the format of %s', (locale, date) => {
    expect(shown('On 2026-12-06.', { locale })).toHaveTextContent(`On ${date}.`)
  })

  it.each([
    ['Zuletzt am 2026-12-06.', 'Zuletzt am 06.12.2026.'],
    ['2026-12-01 bis 2026-12-06: 3 Fahrten', '01.12.2026 bis 06.12.2026: 3 Fahrten'],
    ['(2026-12-06), "2024-02-29"', '(06.12.2026), "29.02.2024"'],
    ['**2026-12-06** und *2026-12-07*', '06.12.2026 und 07.12.2026'],
    ['- 2026-12-06 12 km', '06.12.2026 12 km'],
    ['| Tag | km |\n|---|---|\n| 2026-12-06 | 12 |', '06.12.2026'],
    ['# Tour 2026-12-06', 'Tour 06.12.2026'],
    ['_2026-12-06_ und ~~2026-12-07~~', '06.12.2026 und 07.12.2026'],
    ['2026-12-06 [Tour](/a), [x] 2026-12-07', '06.12.2026 Tour, [x] 07.12.2026'],
    ['2026-12-05 \\[x\\] 2026-12-06', '05.12.2026 [x] 06.12.2026'],
    ['2026-12-05 x\\] 2026-12-06', '05.12.2026 x] 06.12.2026'],
    ['Am **2026-12-06**: `km` 2026-12-07', 'Am 06.12.2026: km 07.12.2026'],
  ])('replace the day in %j', (text, want) => {
    expect(shown(text)).toHaveTextContent(want)
  })

  it.each([
    'kein Tag: 2026-02-30, 2026-13-01, 0000-01-01',
    '2026-12-06T10:15:00Z und 2026-12-06 10:15',
    'tour-2026-12-06.gpx, 2026-12-06.fit, 2026-12-06_abend.gpx, tour_2026-12-06',
    'fotos/2026-12-06/bild.jpg, 2026-12-01/2026-12-06',
    'Lauf-2026-12-06-a1, a2026-12-06, 12026-12-061, 2026-12-06-07, v:2026-12-06',
    'nur 2026-12 oder 2026',
    'Lauf(2026-12-06).gpx, Tour[2026-12-06].fit, (2026-12-06).gpx',
    '2026-12-06(1).gpx, 2026-12-06[1].fit',
    '2026-12-06  10:15, 2026-12-06\t10:15, 2026-12-06\u00a010:15',
    '[Tour 2026-12-06] und [Tour 2026-12-06][id]',
    '[Tour [Notiz] 2026-12-06] und 2026-12-06~.fit, 2026-12-06-(1).gpx, 2026-12-06~1.gpx',
  ])('leave %j as it is', text => {
    expect(shown(text).textContent).toBe(text)
  })

  it('leave names and timestamps with emphasis as they are', () => {
    expect(
      shown('2026-12-06 **09:00**, **2026-12-06** 09:00, Lauf**2026-12-06**, **2026-12-06**.gpx').textContent,
    ).toBe('2026-12-06 09:00, 2026-12-06 09:00, Lauf2026-12-06, 2026-12-06.gpx')
  })

  it.each(['*', '[', ']', '(', ')', '.', ' ', '1', '2026-12-06', '2026-12-06 '])(
    'are found in linear time in a long run of %j',
    run => {
      const plugin = markdownDates({ locale: 'de-DE' })
      const time = (length: number) => {
        const value = `2026-12-06${run.repeat(length / run.length)}x`
        const started = performance.now()
        plugin({ type: 'paragraph', children: [{ type: 'text', value }] })
        return performance.now() - started
      }
      time(16_000)
      // Quadratic time would take minutes here.
      expect(time(1_600_000)).toBeLessThan(5_000)
    },
  )

  it('stay the same in code and links', () => {
    const container = shown(
      'Siehe `2026-12-06`, [Tour 2026-12-06](/activities?date=2026-12-06) und https://example.org/2026-12-06\n\n```\n2026-12-06\n```',
    )
    expect([...container.querySelectorAll('code')].map(code => code.textContent?.trim())).toEqual([
      '2026-12-06',
      '2026-12-06',
    ])
    expect([...container.querySelectorAll('a')].map(link => [link.textContent, link.getAttribute('href')])).toEqual([
      ['Tour 2026-12-06', '/activities?date=2026-12-06'],
      ['https://example.org/2026-12-06', 'https://example.org/2026-12-06'],
    ])
  })
})

describe('dates in a text that is still being written', () => {
  it.each([
    ['Am 2026-12-06 los', 'Am 2026-12-06 los'],
    ['Am 2026-12-06 los\n', 'Am 2026-12-06 los'],
    ['Am 2026-12-06 los\n\n', 'Am 06.12.2026 los'],
    ['- 2026-12-05\n- 2026-12-06\n- 2026-12-07', '05.12.2026 2026-12-06 2026-12-07'],
    ['| Tag |\n|---|\n| 2026-12-05 |\n| 2026-12-06 |\n| 2026-12-07', 'Tag 05.12.2026 2026-12-06 2026-12-07'],
  ])('change in the finished blocks of %j', (text, want) => {
    const blocks = shown(text, { streaming: true }).querySelectorAll('p, li, th, td')
    const got = [...blocks].map(block => block.textContent?.trim()).join(' ')
    expect(got).toBe(want)
  })

  it.each([
    'Am 2026-12-06 los\n\nDann _2026-12-07_ und `2026-12-06` x\n\nEnde 2026-12-08.',
    '- Am 2026-12-06\n**Fazit 2026-12-07**\n-x\n\nEnde',
    'Am 2026-12-06\n#a\n***b\n<div\n<divx\n\nEnde',
    'Am 2026-12-06\n---\n\nAm 2026-12-07 09:**15**\n\nEnde',
    '2026-12-06 | km\n---|---\n2026-12-07 | 12\n2026-12-08 | 13\n\nEnde',
    'Zur [Tour 2026-12-06][id] und [2026-12-06]\n\nAm 2026-12-07\n\n[id]: /activities/1\n[2026-12-06]: /a',
    '[a \\] 2026-12-06 x](/u)\n\nEnde',
    '[a \\] 2026-12-06 x][id]\n\nEnde 2026-12-07.\n\n[id]: /activities/1',
    '2026-12-05 [a \\[ 2026-12-06 x][id] 2026-12-07\n\n[id]: /activities/1\n\nEnde',
    '[Tour [Notiz] 2026-12-06][id]\n\nEnde 2026-12-07.\n\n[id]: /activities/1',
  ])('never change back in %j', text => {
    // The days in the order of the text, each by its place.
    const formatted = new Map<number, string>()
    const compare = (step: string) => {
      const days = step.match(/\d{4}-\d\d-\d\d|\d\d\.12\.2026/g) ?? []
      for (const [place, day] of formatted) expect(days[place], step).toBe(day)
      for (const [place, day] of days.entries()) if (day.endsWith('.2026')) formatted.set(place, day)
    }
    for (let end = 1; end <= text.length; end++) {
      compare(shown(text.slice(0, end), { streaming: true }).textContent ?? '')
    }
    compare(shown(text).textContent ?? '')
  })
})
