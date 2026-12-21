type Point = Readonly<{ x: number; y: number }>

// Project onto the finite segment in screen coordinates. Keep the point
// objects immutable and avoid allocating a new point for each hit test.
export function segmentDistanceSquared(point: Point, start: Point, end: Point) {
  const dx = end.x - start.x
  const dy = end.y - start.y
  const lengthSquared = dx * dx + dy * dy
  const along = dx * (point.x - start.x) + dy * (point.y - start.y)
  const fraction = lengthSquared === 0 ? 0 : Math.min(1, Math.max(0, along / lengthSquared))
  const x = fraction === 1 ? end.x : start.x + fraction * dx
  const y = fraction === 1 ? end.y : start.y + fraction * dy
  return (point.x - x) ** 2 + (point.y - y) ** 2
}
