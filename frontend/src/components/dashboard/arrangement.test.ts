import { describe, expect, it } from 'vitest'
import { arrange, type Content } from './arrangement'

const all: Content = { picture: true, gauges: 2, weight: true, training: true, tasks: 4, recent: true }
const of = (content: Partial<Content>) => {
  const { latest, side, sideRows, high, below } = arrange({ ...all, ...content })
  return [latest, side.join(' '), sideRows, high, below.map(part => part.join(' ')).join(', ')]
}
const health = 'readiness hrv weight'

describe('arrange', () => {
  it.each<[string, Partial<Content>, unknown[]]>([
    ['with everything', {}, [2, health, 'first', true, 'training 1, recent 1, open 1']],
    ['without open tasks', { tasks: 0 }, [2, health, 'first', true, 'training 1, recent 2']],
    ['without training', { training: false }, [2, health, 'first', true, 'recent 2, open 1']],
    ['without both', { tasks: 0, training: false }, [2, health, 'first', true, 'recent 3']],
    ['without further activities', { recent: false }, [2, health, 'first', true, 'training 2, open 1']],
  ])('lets readiness and HRV share the height of the picture %s', (_, content, expected) =>
    expect(of(content)).toEqual(expected),
  )

  it.each<[string, Partial<Content>, unknown[]]>([
    ['everything else', { gauges: 1 }, [2, `${health} training open`, 'both', true, 'recent 2']],
    ['no open task', { gauges: 1, tasks: 0 }, [2, `${health} training open`, 'both', false, 'recent 2']],
    ['no training', { gauges: 1, training: false }, [2, `${health} open`, 'both', false, 'recent 2']],
    ['one task', { gauges: 1, training: false, tasks: 1 }, [2, `${health} open`, 'first', false, 'recent 3']],
    ['weight only', { gauges: 1, training: false, tasks: 0 }, [3, `${health} open`, 'second', false, 'recent 2']],
  ])('places the side with one gauge and %s', (_, content, expected) => expect(of(content)).toEqual(expected))

  it.each<[string, Partial<Content>, unknown[]]>([
    ['training and tasks', {}, [2, 'training open weight', 'both', false, 'recent 2']],
    ['many tasks', { tasks: 6 }, [2, 'training open weight', 'both', true, 'recent 2']],
    ['training alone', { tasks: 0, weight: false }, [2, 'training open weight', 'first', false, 'recent 3']],
    ['tasks', { training: false }, [2, 'open weight', 'first', false, 'recent 3']],
    ['one task', { training: false, weight: false, tasks: 1 }, [3, 'open weight', 'second', false, 'recent 2']],
    ['nothing', { training: false, weight: false, tasks: 0 }, [3, '', 'first', false, 'recent 3']],
    [
      'weight, without a second row',
      { training: false, tasks: 0, recent: false },
      [2, 'open weight', 'first', false, ''],
    ],
  ])('places the side without readiness and HRV and with %s', (_, content, expected) =>
    expect(of({ gauges: 0, ...content })).toEqual(expected),
  )

  it.each<[string, Partial<Content>, unknown[]]>([
    ['with health', {}, [2, `${health} open`, 'both', false, 'training 1, recent 1']],
    ['with open tasks only', { gauges: 0 }, [2, 'open weight', 'both', false, 'training 1, recent 1']],
    ['with neither', { gauges: 0, tasks: 0 }, [3, '', 'both', false, 'training 1, recent 2, weight 1']],
    ['without training', { training: false }, [2, `${health} open`, 'both', false, 'recent 2']],
    ['without further activities', { recent: false }, [2, `${health} open`, 'both', false, 'training 2']],
  ])('goes without a picture %s', (_, content, expected) =>
    expect(of({ picture: false, ...content })).toEqual(expected),
  )
})
