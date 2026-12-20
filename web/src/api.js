import { reactive } from 'vue'

export const toastState = reactive({
  items: []
})

let toastSeq = 1
export function notify(msg, type = 'success') {
  const id = toastSeq++
  toastState.items.push({ id, msg, type })
  setTimeout(() => {
    const idx = toastState.items.findIndex(x => x.id === id)
    if (idx >= 0) toastState.items.splice(idx, 1)
  }, 3200)
}

export async function apiFetch(url, options = {}) {
  const opts = {
    credentials: 'same-origin',
    ...options,
    headers: {
      ...(options.body && !(options.body instanceof FormData)
        ? { 'Content-Type': 'application/json' }
        : {}),
      ...(options.headers || {})
    }
  }
  if (opts.body && !(opts.body instanceof FormData) && typeof opts.body !== 'string') {
    opts.body = JSON.stringify(opts.body)
  }
  const resp = await fetch(url, opts)
  const data = await resp.json().catch(() => ({}))
  if (!resp.ok || data.ok === false) {
    const err = new Error(data.message || `请求失败 (HTTP ${resp.status})`)
    err.status = resp.status
    throw err
  }
  return data.data
}

export async function copyText(text, label = '已复制到剪贴板', current = () => true) {
  if (!text || !current()) return false
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      if (label && current()) notify(label, 'success')
      return true
    }
  } catch (_) {}
  if (!current()) return false
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.focus()
    ta.select()
    document.execCommand('copy')
    document.body.removeChild(ta)
    if (label) notify(label, 'success')
    return true
  } catch (e) {
    notify('自动复制受浏览器限制，请手动点击复制', 'error')
    return false
  }
}

export const FORMAT_OPTIONS = [
  { key: 'markdown', label: 'Markdown', short: 'MD' },
  { key: 'bbcode', label: '论坛 BBCode', short: 'BBCode' },
  { key: 'url', label: '图片直链', short: '直链' },
  { key: 'html', label: 'HTML 标签', short: 'HTML' },
  { key: 'md_thumb', label: 'MD 缩略图放大', short: 'MD缩略' },
  { key: 'bb_thumb', label: 'BBCode 缩略图放大', short: 'BB缩略' }
]

export function getLinkByFormat(img, fmt) {
  if (!img || !img.links) return ''
  switch (fmt) {
    case 'bbcode':
      return img.links.bbcode
    case 'url':
      return img.links.url
    case 'html':
      return img.links.html
    case 'md_thumb':
      return img.links.markdown_with_link
    case 'bb_thumb':
      return img.links.bbcode_with_thumb
    case 'markdown':
    default:
      return img.links.markdown
  }
}

export function formatBytes(bytes) {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  const i = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)))
  const val = bytes / Math.pow(1024, i)
  return `${val >= 100 || i === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[i]}`
}

export function formatTime(unixSec) {
  if (!unixSec) return '—'
  const d = new Date(unixSec * 1000)
  const pad = n => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}
