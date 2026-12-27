<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { UploadCloud, Link2, Copy, CheckCircle2, AlertCircle, Trash2, Sparkles, Lock, Globe } from 'lucide-vue-next'
import { FORMAT_OPTIONS, apiFetch, copyText, formatBytes, getLinkByFormat, notify } from '../api'
import LightboxModal from './LightboxModal.vue'
import CaptchaWidget from './CaptchaWidget.vue'

const props = defineProps({
  user: Object,
  savePreferences: Function,
  strategies: Array,
  defaultWebp: Boolean,
  defaultWatermark: Boolean,
  canUploadOriginal: Boolean,
  canUrlFetch: Boolean,
  maxSizeMb: Number,
  captchaProvider: String,
  captchaOnGuestUpload: Boolean,
  turnstileSiteKey: String
})
const emit = defineEmits(['uploaded', 'session-invalid'])

const albums = ref([])
const dragging = ref(false)
const fileInput = ref(null)
const uploadMode = ref('file') // 'file' | 'url'
const urlInput = ref('')
const fetchingUrls = ref(false)
const activeImage = ref(null)
const guestCaptchaRef = ref(null)
const emptyCaptcha = () => ({ captcha_id: '', captcha_code: '', turnstile_token: '' })
const guestCaptchaData = ref(emptyCaptcha())
const guestCaptchaPending = ref(false)
const needGuestCaptcha = computed(() => !props.user && props.captchaOnGuestUpload && props.captchaProvider && props.captchaProvider !== 'off')

const newOptions = () => ({
  strategy_id: props.user?.default_strategy_id || 0,
  album_id: 0,
  visibility: 'public',
  convert_webp: props.canUploadOriginal ? (props.defaultWebp ?? true) : true,
  watermark: props.defaultWatermark ?? false,
  copy_format: props.user?.preferences?.default_format || 'markdown',
  auto_copy: props.user?.preferences?.auto_copy ?? true
})
const opts = reactive(newOptions())
const savedPrefs = {}
const pendingPrefs = new Map()
const uploadPreferenceValues = u => ({
  strategy_id: u?.default_strategy_id || 0,
  copy_format: u?.preferences?.default_format || 'markdown',
  auto_copy: u?.preferences?.auto_copy ?? true
})
Object.assign(savedPrefs, uploadPreferenceValues(props.user))

watch(() => uploadPreferenceValues(props.user), (next, previous) => {
  for (const key of Object.keys(next)) {
    if (next[key] === previous[key]) continue
    savedPrefs[key] = next[key]
    if (!pendingPrefs.has(key)) opts[key] = next[key]
  }
})

watch(() => props.canUploadOriginal, allowed => {
  if (!allowed) opts.convert_webp = true
})

watch(() => props.canUrlFetch, allowed => {
  if (!allowed) {
    uploadMode.value = 'file'
    urlInput.value = ''
  }
})

const queue = ref([]) // { id, name, size, status: 'uploading'|'done'|'error', error, result }
let qSeq = 1

async function loadAlbums() {
  if (!props.user) return
  const generation = uploadGeneration
  try {
    const result = await apiFetch('/api/app/albums')
    if (isCurrent(generation)) albums.value = result
  } catch (_) {}
}

async function savePref(body) {
  if (!props.user || !props.savePreferences) return
  const key = Object.hasOwn(body, 'default_strategy_id') ? 'strategy_id' :
    Object.hasOwn(body.preferences, 'default_format') ? 'copy_format' : 'auto_copy'
  const generation = uploadGeneration
  const pending = Symbol()
  pendingPrefs.set(key, pending)
  try {
    const updated = await props.savePreferences(body)
    if (isCurrent(generation)) savedPrefs[key] = uploadPreferenceValues(updated)[key]
  } catch (err) {
    if (isCurrent(generation) && pendingPrefs.get(key) === pending) notify(`偏好保存失败：${err.message}`, 'error')
  } finally {
    if (isCurrent(generation) && pendingPrefs.get(key) === pending) {
      pendingPrefs.delete(key)
      opts[key] = savedPrefs[key]
    }
  }
}

const doneImages = computed(() => queue.value.filter(x => x.status === 'done' && x.result).map(x => x.result))

const phaseLabels = { receiving: '上传中…', waiting: '排队中…', processing: '处理中…' }
const polls = new Set()
let mounted = false
let uploadGeneration = 0
let uploadController

function isCurrent(generation) {
  return mounted && generation === uploadGeneration
}

function invalidateUploads() {
  uploadGeneration++
  uploadController?.abort()
  uploadController = undefined
  for (const stop of polls) stop()
  queue.value = []
  albums.value = []
  activeImage.value = null
  dragging.value = false
  uploadMode.value = 'file'
  urlInput.value = ''
  fetchingUrls.value = false
  guestCaptchaData.value = emptyCaptcha()
  guestCaptchaPending.value = false
  pendingPrefs.clear()
  Object.assign(savedPrefs, uploadPreferenceValues(props.user))
  Object.assign(opts, newOptions())
}

watch(() => props.user?.id, () => {
  invalidateUploads()
  if (mounted) loadAlbums()
}, { flush: 'sync' })

function watchUpload(id, item) {
  const controller = new AbortController()
  const { signal } = controller
  let timer
  function stop() {
    clearTimeout(timer)
    controller.abort()
    polls.delete(stop)
  }
  async function poll() {
    try {
      const { state } = await apiFetch(`/api/app/upload-status/${id}`, { signal, cache: 'no-store' })
      if (!signal.aborted) item.phase = state === 'waiting' || state === 'processing' ? state : 'receiving'
    } catch (_) {
      // Status is advisory; only the upload response determines success.
    }
    if (!signal.aborted) timer = setTimeout(poll, 2000)
  }
  timer = setTimeout(poll, 2000)
  polls.add(stop)
  return stop
}

async function uploadFile(fd, item, signal, owner) {
  const options = { method: 'POST', body: fd, signal, headers: { 'X-Upload-Owner': owner } }
  let stop
  if (mounted) {
    try {
      const bytes = crypto.getRandomValues(new Uint8Array(16))
      const id = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
      stop = watchUpload(id, item)
      options.headers['X-Upload-Id'] = id
    } catch (_) {
      // Status is optional; send the same upload without an ID.
    }
  }
  try {
    return await apiFetch('/api/app/upload', options)
  } finally {
    stop?.()
  }
}

async function handleFiles(fileList) {
  if (!mounted) return
  const generation = uploadGeneration
  const owner = props.user ? String(props.user.id) : 'guest'
  const current = () => isCurrent(generation)
  try {
    uploadController ??= new AbortController()
  } catch (_) {
    // The generation guard still prevents dispatch and stale callbacks.
  }
  const signal = uploadController?.signal
  const files = Array.from(fileList || []).filter(f => f && f.type.startsWith('image/'))
  if (!files.length) {
    return notify('请选择或粘贴有效的图片文件（JPG / PNG / WebP / GIF）', 'error')
  }

  const captcha = needGuestCaptcha.value ? guestCaptchaData.value : null
  if (captcha) {
    if (files.length !== 1) return notify('游客验证每次只可上传一张图片，请重新选择', 'error')
    if (guestCaptchaPending.value) return notify('请等待当前图片上传结束，再完成新的验证', 'error')
    const ready = props.captchaProvider === 'turnstile'
      ? !!captcha.turnstile_token
      : !!(captcha.captcha_id && captcha.captcha_code.trim())
    if (!ready) return notify('请先完成新的游客验证', 'error')
    guestCaptchaPending.value = true
    guestCaptchaData.value = emptyCaptcha()
  }

  const batchResults = []
  for (const file of files) {
    if (!current()) return
    const item = reactive({
      id: qSeq++,
      name: file.name || `paste-${Date.now()}.png`,
      size: file.size,
      status: 'uploading',
      phase: 'receiving',
      error: '',
      result: null
    })
    queue.value.unshift(item)

    const fd = new FormData()
    fd.append('file', file, item.name)
    if (opts.strategy_id) fd.append('strategy_id', String(opts.strategy_id))
    if (opts.album_id) fd.append('album_id', String(opts.album_id))
    fd.append('visibility', opts.visibility)
    fd.append('convert_webp', String(opts.convert_webp))
    fd.append('watermark', String(opts.watermark))
    if (captcha) {
      fd.append('captcha_id', captcha.captcha_id || '')
      fd.append('captcha_code', captcha.captcha_code || '')
      fd.append('turnstile_token', captcha.turnstile_token || '')
    }

    try {
      const res = await uploadFile(fd, item, signal, owner)
      if (!current()) return
      item.status = 'done'
      item.result = res
      batchResults.push(res)
    } catch (e) {
      if (!current()) return
      if (e.status === 401) {
        invalidateUploads()
        emit('session-invalid')
        return
      }
      item.status = 'error'
      item.error = e.message
      notify(`${item.name}: ${e.message}`, 'error')
    } finally {
      if (captcha && current()) {
        guestCaptchaData.value = emptyCaptcha()
        guestCaptchaPending.value = false
        guestCaptchaRef.value?.refresh()
      }
    }
  }

  if (current() && batchResults.length > 0) {
    emit('uploaded')
    if (opts.auto_copy) {
      const joined = batchResults.map(img => getLinkByFormat(img, opts.copy_format)).join('\n')
      const fmtObj = FORMAT_OPTIONS.find(f => f.key === opts.copy_format)
      await copyText(joined, `上传完成！已自动复制 ${batchResults.length} 张图的 ${fmtObj?.short || opts.copy_format} 代码`, current)
    } else {
      notify(`成功上传 ${batchResults.length} 张图片`)
    }
  }
}

function parseUrlLines(raw) {
  const seen = new Set()
  const list = []
  for (const line of String(raw || '').split(/[\r\n\s]+/)) {
    const u = line.trim()
    if (!u) continue
    if (!seen.has(u)) {
      seen.add(u)
      list.push(u)
    }
  }
  return list
}

function urlDisplayName(raw) {
  try {
    const u = new URL(raw)
    const seg = u.pathname.split('/').filter(Boolean).pop()
    if (seg) return decodeURIComponent(seg)
    return u.hostname
  } catch (_) {
    return raw.slice(0, 48)
  }
}

async function handleURLs() {
  if (!mounted || !props.canUrlFetch || fetchingUrls.value) return
  const generation = uploadGeneration
  const owner = props.user ? String(props.user.id) : 'guest'
  const current = () => isCurrent(generation)
  const submitted = urlInput.value
  const urls = parseUrlLines(submitted)
  if (!urls.length) {
    return notify('请输入至少一条 http:// 或 https:// 链接', 'error')
  }
  const invalid = urls.find(u => !/^https?:\/\//i.test(u))
  if (invalid) {
    return notify(`链接格式无效：${invalid.slice(0, 60)}`, 'error')
  }

  // Bootstrap lists visible strategies in the server's default selection order.
  const strategies = props.strategies || []
  const strategy = opts.strategy_id === 0
    ? strategies.find(st => st.is_default) || strategies[0]
    : strategies.find(st => st.id === opts.strategy_id)
  const strategyId = strategy?.id
  if (!Number.isSafeInteger(strategyId) || strategyId <= 0) {
    return notify('存储策略不可用，请刷新后重新选择', 'error')
  }

  const captcha = needGuestCaptcha.value ? guestCaptchaData.value : null
  if (captcha) {
    if (urls.length !== 1) return notify('游客验证每次只可转存一条链接，请保留一条', 'error')
    if (guestCaptchaPending.value) return notify('请等待当前请求结束，再完成新的验证', 'error')
    const ready = props.captchaProvider === 'turnstile'
      ? !!captcha.turnstile_token
      : !!(captcha.captcha_id && captcha.captcha_code.trim())
    if (!ready) return notify('请先完成新的游客验证', 'error')
    guestCaptchaPending.value = true
    guestCaptchaData.value = emptyCaptcha()
  }

  const maxBatch = captcha ? 1 : 10
  if (urls.length > maxBatch) {
    notify(`单次最多批量转存 ${maxBatch} 条链接，已自动截取前 ${maxBatch} 条`)
  }

  try {
    uploadController ??= new AbortController()
  } catch (_) {}
  const signal = uploadController?.signal

  const batch = { ...opts }
  const succeeded = new Set()
  fetchingUrls.value = true
  const batchResults = []
  try {
    for (const rawUrl of urls.slice(0, maxBatch)) {
      if (!current()) return
      const item = reactive({
        id: qSeq++,
        name: urlDisplayName(rawUrl),
        size: 0,
        status: 'uploading',
        phase: 'receiving',
        error: '',
        result: null
      })
      queue.value.unshift(item)

      const body = {
        url: rawUrl,
        strategy_id: strategyId,
        album_id: Number(batch.album_id) || 0,
        visibility: batch.visibility,
        convert_webp: batch.convert_webp,
        watermark: batch.watermark,
        ...(captcha ? {
          captcha_id: captcha.captcha_id || '',
          captcha_code: captcha.captcha_code || '',
          turnstile_token: captcha.turnstile_token || ''
        } : {})
      }
      const options = { method: 'POST', body, signal, headers: { 'X-Upload-Owner': owner } }
      let stop
      try {
        const bytes = crypto.getRandomValues(new Uint8Array(16))
        const id = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
        stop = watchUpload(id, item)
        options.headers['X-Upload-Id'] = id
      } catch (_) {}

      try {
        const res = await apiFetch('/api/app/upload-url', options)
        if (!current()) return
        if (typeof res?.key !== 'string' || !/^[abcdefghijkmnpqrstuvwxyz23456789]{26}$/.test(res.key)) {
          throw new Error('转存响应缺少有效图片标识，请核对图库后再试')
        }
        item.status = 'done'
        item.result = res
        batchResults.push(res)
        succeeded.add(rawUrl)
      } catch (e) {
        if (!current()) return
        if (e.status === 401) {
          invalidateUploads()
          emit('session-invalid')
          return
        }
        item.status = 'error'
        item.error = e.message
        notify(`${item.name}: ${e.message}`, 'error')
      } finally {
        stop?.()
        if (captcha && current()) {
          guestCaptchaData.value = emptyCaptcha()
          guestCaptchaPending.value = false
          guestCaptchaRef.value?.refresh()
        }
      }
    }

    if (current() && batchResults.length > 0) {
      if (urlInput.value === submitted) {
        urlInput.value = urls.filter(url => !succeeded.has(url)).join('\n')
      }
      emit('uploaded')
      if (batch.auto_copy) {
        const joined = batchResults.map(img => getLinkByFormat(img, batch.copy_format)).join('\n')
        const fmtObj = FORMAT_OPTIONS.find(f => f.key === batch.copy_format)
        await copyText(joined, `转存完成！已自动复制 ${batchResults.length} 张图的 ${fmtObj?.short || batch.copy_format} 代码`, current)
      } else {
        notify(`成功转存 ${batchResults.length} 张图片`)
      }
    }
  } finally {
    if (current()) fetchingUrls.value = false
  }
}

function onDrop(e) {
  dragging.value = false
  if (e.dataTransfer?.files?.length) {
    handleFiles(e.dataTransfer.files)
  }
}

function onPaste(e) {
  const tag = document.activeElement?.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA') return
  const items = e.clipboardData?.items
  if (!items) return
  const files = []
  for (const it of items) {
    if (it.type && it.type.startsWith('image/')) {
      const f = it.getAsFile()
      if (f) files.push(f)
    }
  }
  if (files.length) {
    e.preventDefault()
    handleFiles(files)
  }
}

function copyBatchAll(fmt) {
  const list = [...doneImages.value].reverse()
  if (!list.length) return
  const txt = list.map(img => getLinkByFormat(img, fmt)).join('\n')
  const fmtObj = FORMAT_OPTIONS.find(f => f.key === fmt)
  copyText(txt, `已按上传顺序复制全部 ${list.length} 张 ${fmtObj?.label || fmt}`)
}

function savedBadge(img) {
  if (!img?.origin_size_bytes || img.origin_size_bytes <= img.size_bytes) return ''
  const pct = Math.round(((img.origin_size_bytes - img.size_bytes) / img.origin_size_bytes) * 100)
  return pct > 0 ? `省 ${pct}%` : ''
}

onMounted(() => {
  mounted = true
  loadAlbums()
  window.addEventListener('paste', onPaste)
})
onBeforeUnmount(() => {
  mounted = false
  invalidateUploads()
  window.removeEventListener('paste', onPaste)
})
</script>

<template>
  <div class="space-y-5">
    <!-- Quick Forum Upload Toolbar -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-4 shadow-xs flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2.5">
        <select v-if="strategies?.length" v-model="opts.strategy_id" @change="savePref({ default_strategy_id: Number(opts.strategy_id) || 0 })" class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
          <option :value="0">默认存储策略</option>
          <option v-for="st in strategies" :key="st.id" :value="st.id">存储: {{ st.name }}</option>
        </select>

        <select v-if="user" v-model="opts.album_id" class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
          <option :value="0">相册: 未分类</option>
          <option v-for="al in albums" :key="al.id" :value="al.id">相册: {{ al.name }}</option>
        </select>

        <button type="button" :disabled="!user" @click="user && (opts.visibility = opts.visibility === 'public' ? 'private' : 'public')"
          :class="opts.visibility === 'private' ? 'bg-amber-500/15 text-amber-700 dark:text-amber-300 border-amber-400/40' : 'bg-slate-50 dark:bg-slate-800 text-slate-700 dark:text-slate-300 border-slate-200 dark:border-slate-700'"
          class="px-3 py-1.5 text-xs rounded-xl border inline-flex items-center gap-1.5 font-medium transition">
          <Lock v-if="opts.visibility === 'private'" class="w-3.5 h-3.5" />
          <Globe v-else class="w-3.5 h-3.5 text-emerald-500" />
          <span>{{ !user ? '游客仅可上传公开图片' : opts.visibility === 'private' ? '仅自己可见' : '公开外链' }}</span>
        </button>

        <label v-if="canUploadOriginal"
          :class="!opts.convert_webp ? 'border-emerald-400/60 bg-emerald-50/70 dark:bg-emerald-950/30 text-emerald-700 dark:text-emerald-300' : 'border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800'"
          class="px-3 py-1.5 text-xs rounded-xl border inline-flex items-center gap-1.5 cursor-pointer select-none transition">
          <input type="checkbox" v-model="opts.convert_webp" class="accent-indigo-600 rounded" />
          <span>{{ opts.convert_webp ? '转 WebP 压缩' : '无损原图 (净除EXIF)' }}</span>
        </label>
        <span v-else class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-100 dark:bg-slate-800/70 text-slate-500 inline-flex items-center gap-1.5 select-none" title="当前身份仅允许自动压缩上传">
          <input type="checkbox" checked disabled class="accent-indigo-600 rounded opacity-60" />
          <span>强制 WebP 压缩</span>
        </span>

        <label class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 inline-flex items-center gap-1.5 cursor-pointer select-none">
          <input type="checkbox" v-model="opts.watermark" class="accent-indigo-600 rounded" />
          <span>添加水印</span>
        </label>
      </div>

      <div class="flex flex-wrap items-center gap-2.5">
        <div class="flex items-center gap-1.5 text-xs">
          <span class="text-slate-400">默认格式:</span>
          <select v-model="opts.copy_format" @change="savePref({ preferences: { default_format: opts.copy_format } })" class="px-2.5 py-1.5 text-xs font-medium rounded-xl border border-indigo-200 dark:border-indigo-800/60 bg-indigo-50/60 dark:bg-indigo-950/40 text-indigo-700 dark:text-indigo-300">
            <option v-for="f in FORMAT_OPTIONS" :key="f.key" :value="f.key">{{ f.label }}</option>
          </select>
        </div>

        <label class="text-xs inline-flex items-center gap-1.5 cursor-pointer select-none text-slate-600 dark:text-slate-300">
          <input type="checkbox" v-model="opts.auto_copy" @change="savePref({ preferences: { auto_copy: opts.auto_copy } })" class="accent-indigo-600 rounded" />
          <span>传完自动复制</span>
        </label>
      </div>
    </div>

    <!-- Guest Captcha Gate (when enabled by admin) -->
    <div v-if="needGuestCaptcha" class="bg-white dark:bg-slate-900 border border-amber-200 dark:border-amber-800/50 rounded-2xl p-4 flex flex-wrap items-center justify-between gap-3">
      <div class="text-xs text-slate-600 dark:text-slate-300">
        <span class="font-semibold text-amber-600 dark:text-amber-400">游客上传验证：</span>每次完成验证后，只能选择、拖放或粘贴一张图片
      </div>
      <div class="w-full sm:w-80">
        <CaptchaWidget ref="guestCaptchaRef" :provider="captchaProvider" :site-key="turnstileSiteKey" @change="v => (guestCaptchaData = v)" />
      </div>
    </div>

    <!-- Main Upload Area (with optional URL import mode tab) -->
    <div class="space-y-3">
      <div v-if="canUrlFetch" role="tablist" aria-label="上传方式" class="inline-flex items-center gap-1 p-1 rounded-xl bg-slate-100 dark:bg-slate-800/80 border border-slate-200/80 dark:border-slate-700/80">
        <button type="button" role="tab" :aria-selected="uploadMode === 'file'" @click="uploadMode = 'file'"
          :class="uploadMode === 'file' ? 'bg-white dark:bg-slate-900 text-indigo-600 dark:text-indigo-400 shadow-2xs font-semibold' : 'text-slate-600 dark:text-slate-400 hover:text-slate-900 dark:hover:text-slate-200'"
          class="px-3.5 py-1.5 rounded-lg text-xs inline-flex items-center gap-1.5 transition">
          <UploadCloud class="w-3.5 h-3.5" /> 本地文件上传
        </button>
        <button type="button" role="tab" :aria-selected="uploadMode === 'url'" @click="uploadMode = 'url'"
          :class="uploadMode === 'url' ? 'bg-white dark:bg-slate-900 text-indigo-600 dark:text-indigo-400 shadow-2xs font-semibold' : 'text-slate-600 dark:text-slate-400 hover:text-slate-900 dark:hover:text-slate-200'"
          class="px-3.5 py-1.5 rounded-lg text-xs inline-flex items-center gap-1.5 transition">
          <Link2 class="w-3.5 h-3.5" /> 网络链接转存
        </button>
      </div>

      <!-- Tactile Drop & Paste Zone -->
      <div
        v-if="!canUrlFetch || uploadMode === 'file'"
        @dragover.prevent="dragging = true"
        @dragleave.prevent="dragging = false"
        @drop.prevent="onDrop"
        @click="fileInput?.click()"
        :class="dragging ? 'border-indigo-500 bg-indigo-50/70 dark:bg-indigo-950/30 scale-[1.005]' : 'border-slate-300/90 dark:border-slate-700 bg-white dark:bg-slate-900 hover:border-indigo-400 dark:hover:border-indigo-500'"
        class="border-2 border-dashed rounded-2xl p-10 sm:p-14 text-center cursor-pointer transition-all duration-200 shadow-xs">
        <input ref="fileInput" type="file" accept="image/*" :multiple="!needGuestCaptcha" class="hidden" @change="handleFiles($event.target.files); $event.target.value = ''" />
        <div class="w-14 h-14 mx-auto rounded-2xl bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 flex items-center justify-center mb-4">
          <UploadCloud class="w-7 h-7" />
        </div>
        <h2 class="text-base sm:text-lg font-semibold">
          {{ needGuestCaptcha ? '拖拽一张图片' : '拖拽多张图片' }}到这里、点击选择，或直接按 <kbd class="px-2 py-0.5 text-xs font-mono rounded-md bg-slate-100 dark:bg-slate-800 border border-slate-300 dark:border-slate-700">Ctrl + V</kbd> 粘贴截图
        </h2>
        <p class="text-xs text-slate-500 dark:text-slate-400 mt-2">
          单图最大 {{ maxSizeMb || 100 }} MB · 自动扶正方向并净除 EXIF 定位隐私 · 动态 GIF 自动原样保护
        </p>
      </div>

      <!-- Remote URL Import Panel -->
      <div
        v-else
        class="border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 rounded-2xl p-6 sm:p-8 shadow-xs space-y-4">
        <div class="flex items-start gap-3">
          <div class="w-11 h-11 rounded-2xl bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 flex items-center justify-center shrink-0">
            <Link2 class="w-5 h-5" />
          </div>
          <div class="space-y-1">
            <h2 class="text-base font-semibold">通过网络链接转存图片</h2>
            <p class="text-xs text-slate-500 dark:text-slate-400">
              支持图片直链（JPG / PNG / WebP / GIF）及普通网页链接（自动提取 <code class="font-mono">og:image</code> 封面图）。{{ needGuestCaptcha ? '游客每次可转存 1 条链接。' : '每行一条，单次最多批量 10 条。' }}
            </p>
          </div>
        </div>
        <textarea
          v-model="urlInput"
          :rows="needGuestCaptcha ? 2 : 5"
          :disabled="fetchingUrls"
          placeholder="https://example.com/photo.jpg&#10;https://example.com/article"
          class="w-full px-3.5 py-2.5 text-xs font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 focus:outline-none focus:ring-2 focus:ring-indigo-500/40"
        ></textarea>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-[11px] text-slate-400">单图最大 {{ maxSizeMb || 100 }} MB · 自动拦截内网地址与本图床自身域名</span>
          <div class="flex items-center gap-2">
            <button type="button" :disabled="fetchingUrls || !urlInput" @click="urlInput = ''" class="px-3.5 py-2 rounded-xl border border-slate-200 dark:border-slate-700 text-xs text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50 transition">
              清空
            </button>
            <button type="button" :disabled="fetchingUrls" @click="handleURLs" class="px-5 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-semibold shadow-sm shadow-indigo-600/20 inline-flex items-center gap-1.5 disabled:opacity-50 transition">
              <Link2 class="w-3.5 h-3.5" /> {{ fetchingUrls ? '转存中…' : '开始转存' }}
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- Batch Copy Bar + Upload Results -->
    <div v-if="queue.length" class="space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2 bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-xl px-4 py-2.5">
        <div class="text-xs font-medium text-slate-600 dark:text-slate-300 flex items-center gap-1.5">
          <Sparkles class="w-4 h-4 text-indigo-500" />
          <span>本次上传队列 ({{ doneImages.length }} / {{ queue.length }} 完成)</span>
        </div>
        <div class="flex flex-wrap items-center gap-1.5">
          <button v-if="doneImages.length > 1" v-for="f in FORMAT_OPTIONS.slice(0, 4)" :key="f.key"
            @click="copyBatchAll(f.key)"
            class="px-2.5 py-1 rounded-lg bg-indigo-50 dark:bg-indigo-950/60 hover:bg-indigo-100 dark:hover:bg-indigo-900/60 text-indigo-700 dark:text-indigo-300 text-xs font-medium inline-flex items-center gap-1 transition">
            <Copy class="w-3 h-3" /> 批量复制 {{ f.short }}
          </button>
          <button @click="queue = []" class="px-2.5 py-1 rounded-lg hover:bg-slate-100 dark:hover:bg-slate-800 text-slate-500 text-xs inline-flex items-center gap-1">
            <Trash2 class="w-3 h-3" /> 清空列表
          </button>
        </div>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <div v-for="item in queue" :key="item.id" class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-xl p-3 flex items-center gap-3.5 shadow-2xs">
          <div @click="item.result && (activeImage = item.result)" class="w-16 h-16 rounded-lg bg-slate-100 dark:bg-slate-800 shrink-0 overflow-hidden flex items-center justify-center cursor-pointer">
            <img v-if="item.result" :src="item.result.links?.thumbnail_url" class="w-full h-full object-cover" />
            <div v-else-if="item.status === 'uploading'" class="w-5 h-5 border-2 border-indigo-500 border-t-transparent rounded-full animate-spin"></div>
            <AlertCircle v-else class="w-6 h-6 text-rose-500" />
          </div>

          <div class="min-w-0 flex-1 space-y-1.5">
            <div class="flex items-center justify-between gap-2">
              <span class="text-xs font-semibold truncate" :title="item.name">{{ item.name }}</span>
              <span v-if="item.status === 'uploading'" class="text-[11px] text-indigo-500 font-medium shrink-0" aria-live="polite">{{ phaseLabels[item.phase] }}</span>
              <span v-else-if="item.status === 'error'" class="text-[11px] text-rose-500 truncate">{{ item.error }}</span>
              <span v-else-if="item.result" class="text-[11px] text-slate-500 shrink-0 inline-flex items-center gap-1">
                <CheckCircle2 class="w-3.5 h-3.5 text-emerald-500" />
                {{ formatBytes(item.result.size_bytes) }}
                <span v-if="savedBadge(item.result)" class="px-1.5 py-0.2 rounded bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 font-medium">
                  {{ savedBadge(item.result) }}
                </span>
              </span>
            </div>

            <div v-if="item.result" class="flex flex-wrap items-center gap-1.5">
              <button v-for="f in FORMAT_OPTIONS.slice(0, 4)" :key="f.key"
                @click="copyText(getLinkByFormat(item.result, f.key), `已复制 ${f.label}`)"
                :class="opts.copy_format === f.key ? 'bg-indigo-600 text-white hover:bg-indigo-500' : 'bg-slate-100 dark:bg-slate-800 hover:bg-slate-200 dark:hover:bg-slate-700 text-slate-700 dark:text-slate-300'"
                class="px-2.5 py-1 rounded-lg text-[11px] font-medium inline-flex items-center gap-1 transition">
                <Copy class="w-3 h-3" /> {{ f.short }}
              </button>
              <button @click="activeImage = item.result" class="px-2 py-1 rounded-lg text-[11px] text-slate-500 hover:text-indigo-500">
                更多格式
              </button>
            </div>
          </div>
        </div>
      </div>
    </div>

    <LightboxModal :image="activeImage" @close="activeImage = null" />
  </div>
</template>
