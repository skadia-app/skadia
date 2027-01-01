import { Circle, Frame, RectangleHorizontal } from 'lucide-react'

export const areaModes = [
  { kind: 'viewport', icon: Frame },
  { kind: 'circle', icon: Circle },
  { kind: 'rectangle', icon: RectangleHorizontal },
] as const
