import { shallowRef } from 'vue'
import { put } from '@/utils/request'
import defaultLogo from '@/assets/img/weknora.png'

export type ImageKey = 'logo' | 'logo_dark' | 'favicon'
export type Brand = Record<ImageKey, string> & { system_name: string; revision: string }
export const defaults: Brand = { system_name: 'WeKnora', logo: '', logo_dark: '', favicon: '', revision: '' }
export const branding = shallowRef<Brand>({ ...defaults })
const endpoint = '/api/v1/branding'
const icons = Array.from(document.querySelectorAll<HTMLLinkElement>('link[rel~="icon"],link[rel="apple-touch-icon"]'))
  .map(node => ({ node, href: node.href, type: node.type }))
export const defaultIcon = icons[0]?.href || '/favicon.ico'
export { defaultLogo }
let sequence = 0
function publish(next: Brand) {
  branding.value = next
  document.title = next.system_name
  icons.forEach(({ node, href, type }) => {
    node.type = next.favicon ? 'image/png' : type
    node.href = next.favicon || href
  })
}

export async function loadBrand() {
  const id = ++sequence
  // Same-origin gateways may require a session even for public brand data.
  const res = await fetch(endpoint, { credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(6000) })
  if (!res.ok) throw new Error('Brand unavailable')
  const next: Brand = await res.json()
  if (!next.revision || !next.system_name) throw new Error('Invalid response')
  if (id === sequence) publish(next)
  return next
}

export async function saveBrand(draft: Brand) {
  const next = await put<Brand>('/api/v1/system/admin/branding', draft)
  sequence++
  publish(next)
  localStorage.setItem('wk.brand.revision', next.revision)
  return next
}

export function startBranding() {
  const refresh = () => { void loadBrand().catch(() => {}) }
  refresh()
  window.addEventListener('storage', e => { if (e.key === 'wk.brand.revision') refresh() })
  document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh() })
}
