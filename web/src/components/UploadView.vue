<script setup>
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { UploadCloud, Copy, CheckCircle2, AlertCircle, Trash2, Sparkles, Lock, Globe } from 'lucide-vue-next'
import { FORMAT_OPTIONS, apiFetch, copyText, formatBytes, getLinkByFormat, notify } from '../api'
import LightboxModal from './LightboxModal.vue'
import CaptchaWidget from './CaptchaWidget.vue'

const props = defineProps({
  user: Object,
  strategies: Array,
  defaultWebp: Boolean,
  defaultWatermark: Boolean,
  canUploadOriginal: Boolean,
  maxSizeMb: Number,
  captchaProvider: String,
  captchaOnGuestUpload: Boolean,
  turnstileSiteKey: String
})
const emit = defineEmits(['uploaded'])

const albums = ref([])
const dragging = ref(false)
const fileInput = ref(null)
const activeImage = ref(null)
const guestCaptchaRef = ref(null)
const guestCaptchaData = ref({ captcha_id: '', captcha_code: '', turnstile_token: '' })
const needGuestCaptcha = computed(() => !props.user && props.captchaOnGuestUpload && props.captchaProvider && props.captchaProvider !== 'off')

const opts = reactive({
  strategy_id: props.user?.default_strategy_id || 0,
  album_id: 0,
  visibility: 'public',
  convert_webp: props.canUploadOriginal ? (props.defaultWebp ?? true) : true,
  watermark: props.defaultWatermark ?? false,
  copy_format: props.user?.preferences?.default_format || 'markdown',
  auto_copy: props.user?.preferences?.auto_copy ?? true
})

watch(() => props.canUploadOriginal, allowed => {
  if (!allowed) opts.convert_webp = true
})

const queue = ref([]) // { id, name, size, status: 'uploading'|'done'|'error', error, result }
let qSeq = 1

async function loadAlbums() {
  if (!props.user) return
  try {
    albums.value = await apiFetch('/api/app/albums')
  } catch (_) {}
}

async function savePrefSilently() {
  if (!props.user) return
  try {
    await apiFetch('/api/app/profile/preferences', {
      method: 'PUT',
      body: {
        default_strategy_id: Number(opts.strategy_id) || 0,
        preferences: {
          ...(props.user.preferences || {}),
          default_format: opts.copy_format,
          auto_copy: opts.auto_copy,
          theme: props.user.preferences?.theme || 'system'
        }
      }
    })
  } catch (_) {}
}

const doneImages = computed(() => queue.value.filter(x => x.status === 'done' && x.result).map(x => x.result))

const phaseLabels = { receiving: '上传中…', waiting: '排队中…', processing: '处理中…' }
const polls = new Set()
let mounted = false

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

async function uploadFile(fd, item) {
  const options = { method: 'POST', body: fd }
  let stop
  if (mounted) {
    try {
      const bytes = crypto.getRandomValues(new Uint8Array(16))
      const id = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
      stop = watchUpload(id, item)
      options.headers = { 'X-Upload-Id': id }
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
  const files = Array.from(fileList || []).filter(f => f && f.type.startsWith('image/'))
  if (!files.length) {
    return notify('请选择或粘贴有效的图片文件（JPG / PNG / WebP / GIF）', 'error')
  }

  const batchResults = []
  for (const file of files) {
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
    if (needGuestCaptcha.value) {
      fd.append('captcha_id', guestCaptchaData.value.captcha_id || '')
      fd.append('captcha_code', guestCaptchaData.value.captcha_code || '')
      fd.append('turnstile_token', guestCaptchaData.value.turnstile_token || '')
    }

    try {
      const res = await uploadFile(fd, item)
      item.status = 'done'
      item.result = res
      batchResults.push(res)
      if (needGuestCaptcha.value) guestCaptchaRef.value?.refresh()
    } catch (e) {
      item.status = 'error'
      item.error = e.message
      notify(`${item.name}: ${e.message}`, 'error')
      if (needGuestCaptcha.value) guestCaptchaRef.value?.refresh()
    }
  }

  if (batchResults.length > 0) {
    emit('uploaded')
    if (opts.auto_copy) {
      const joined = batchResults.map(img => getLinkByFormat(img, opts.copy_format)).join('\n')
      const fmtObj = FORMAT_OPTIONS.find(f => f.key === opts.copy_format)
      await copyText(joined, `上传完成！已自动复制 ${batchResults.length} 张图的 ${fmtObj?.short || opts.copy_format} 代码`)
    } else {
      notify(`成功上传 ${batchResults.length} 张图片`)
    }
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
onUnmounted(() => {
  mounted = false
  for (const stop of polls) stop()
  window.removeEventListener('paste', onPaste)
})
</script>

<template>
  <div class="space-y-5">
    <!-- Quick Forum Upload Toolbar -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-4 shadow-xs flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2.5">
        <select v-if="strategies?.length" v-model="opts.strategy_id" @change="savePrefSilently" class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
          <option :value="0">默认存储策略</option>
          <option v-for="st in strategies" :key="st.id" :value="st.id">存储: {{ st.name }}</option>
        </select>

        <select v-if="user" v-model="opts.album_id" class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
          <option :value="0">相册: 未分类</option>
          <option v-for="al in albums" :key="al.id" :value="al.id">相册: {{ al.name }}</option>
        </select>

        <button type="button" @click="opts.visibility = opts.visibility === 'public' ? 'private' : 'public'"
          :class="opts.visibility === 'private' ? 'bg-amber-500/15 text-amber-700 dark:text-amber-300 border-amber-400/40' : 'bg-slate-50 dark:bg-slate-800 text-slate-700 dark:text-slate-300 border-slate-200 dark:border-slate-700'"
          class="px-3 py-1.5 text-xs rounded-xl border inline-flex items-center gap-1.5 font-medium transition">
          <Lock v-if="opts.visibility === 'private'" class="w-3.5 h-3.5" />
          <Globe v-else class="w-3.5 h-3.5 text-emerald-500" />
          <span>{{ opts.visibility === 'private' ? '仅自己可见' : '公开外链' }}</span>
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
          <select v-model="opts.copy_format" @change="savePrefSilently" class="px-2.5 py-1.5 text-xs font-medium rounded-xl border border-indigo-200 dark:border-indigo-800/60 bg-indigo-50/60 dark:bg-indigo-950/40 text-indigo-700 dark:text-indigo-300">
            <option v-for="f in FORMAT_OPTIONS" :key="f.key" :value="f.key">{{ f.label }}</option>
          </select>
        </div>

        <label class="text-xs inline-flex items-center gap-1.5 cursor-pointer select-none text-slate-600 dark:text-slate-300">
          <input type="checkbox" v-model="opts.auto_copy" @change="savePrefSilently" class="accent-indigo-600 rounded" />
          <span>传完自动复制</span>
        </label>
      </div>
    </div>

    <!-- Guest Captcha Gate (when enabled by admin) -->
    <div v-if="needGuestCaptcha" class="bg-white dark:bg-slate-900 border border-amber-200 dark:border-amber-800/50 rounded-2xl p-4 flex flex-wrap items-center justify-between gap-3">
      <div class="text-xs text-slate-600 dark:text-slate-300">
        <span class="font-semibold text-amber-600 dark:text-amber-400">游客上传验证：</span>请先输入验证码后再选择或粘贴图片上传
      </div>
      <div class="w-full sm:w-80">
        <CaptchaWidget ref="guestCaptchaRef" :provider="captchaProvider" :site-key="turnstileSiteKey" @change="v => (guestCaptchaData = v)" />
      </div>
    </div>

    <!-- Tactile Drop & Paste Zone -->
    <div
      @dragover.prevent="dragging = true"
      @dragleave.prevent="dragging = false"
      @drop.prevent="onDrop"
      @click="fileInput?.click()"
      :class="dragging ? 'border-indigo-500 bg-indigo-50/70 dark:bg-indigo-950/30 scale-[1.005]' : 'border-slate-300/90 dark:border-slate-700 bg-white dark:bg-slate-900 hover:border-indigo-400 dark:hover:border-indigo-500'"
      class="border-2 border-dashed rounded-2xl p-10 sm:p-14 text-center cursor-pointer transition-all duration-200 shadow-xs">
      <input ref="fileInput" type="file" accept="image/*" multiple class="hidden" @change="handleFiles($event.target.files); $event.target.value = ''" />
      <div class="w-14 h-14 mx-auto rounded-2xl bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 flex items-center justify-center mb-4">
        <UploadCloud class="w-7 h-7" />
      </div>
      <h2 class="text-base sm:text-lg font-semibold">
        拖拽多张图片到这里、点击选择，或直接按 <kbd class="px-2 py-0.5 text-xs font-mono rounded-md bg-slate-100 dark:bg-slate-800 border border-slate-300 dark:border-slate-700">Ctrl + V</kbd> 粘贴截图
      </h2>
      <p class="text-xs text-slate-500 dark:text-slate-400 mt-2">
        单图最大 {{ maxSizeMb || 100 }} MB · 自动扶正方向并净除 EXIF 定位隐私 · 动态 GIF 自动原样保护
      </p>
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
