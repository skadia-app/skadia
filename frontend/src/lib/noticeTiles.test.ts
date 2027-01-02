import { expect, it } from 'vitest'
import { noticeSource } from './noticeTiles'

it('asks for the tiles of one state', () => {
  expect(noticeSource('/geo-notices/tiles', 'a b', '').tiles).toEqual([
    `${window.location.origin}/api/v1/geo-notices/tiles/{z}/{x}/{y}?state=a%20b`,
  ])
})
