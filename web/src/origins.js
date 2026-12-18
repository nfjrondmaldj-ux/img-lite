// The server sends RFC3339Nano; formatTime takes Unix seconds.
export function updateSeconds(value) {
  const ms = Date.parse(String(value).replace(/\.\d+(?=Z|[+-]\d\d:\d\d$)/, ''))
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : 0
}

// URL() alone also accepts credentials, paths such as /../ and shorthand IPv4.
export function publicOrigin(value) {
  if (typeof value !== 'string') return null
  const raw = value.replace(/^ +| +$/g, '')
  if (!raw) return ''
  const parts = /^(https?):\/\/(\[[a-f\d:.]+\]|[a-z\d.-]+)(?::([1-9]\d{0,4}))?\/?$/i.exec(raw)
  if (!parts) return null
  try {
    const url = new URL(raw)
    const host = parts[2].toLowerCase()
    if (!host.startsWith('[') && (url.hostname !== host || host.length > 253 ||
      host.split('.').some(label => !label || label.length > 63 || label.startsWith('-') || label.endsWith('-')))) return null
    return `${url.protocol}//${url.hostname}${parts[3] ? ':' + parts[3] : ''}`
  } catch {
    return null
  }
}
