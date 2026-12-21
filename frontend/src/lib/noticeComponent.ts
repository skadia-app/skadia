export interface NoticeComponent {
  id: string
  name: string
  version: string | null
  license: string
  kind: 'package' | 'embedded' | 'font' | 'icon' | 'data'
  source?: string
  carriers: string[]
  texts: { hash: string; label: string; role: string }[]
}
