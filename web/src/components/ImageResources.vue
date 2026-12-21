<script setup>
import { computed, onMounted, reactive, ref } from 'vue'
import { apiFetch } from '../api'

const endpoint = '/api/app/admin/image-resources'
const labels = { eco: '节能', balanced: '均衡', high: '高性能', custom: '自定义' }
const current = ref(null)
const draft = reactive({})
const busy = ref(false)
const error = ref('')
const message = ref('')
const profiles = computed(() => current.value?.profiles || [])
const gifEnabled = computed(() => current.value?.gif_supported || current.value?.config.gif_frames != null)
const gifEco = { gif_frames: 100, gif_work: 24000000 }
const gifBalanced = { gif_frames: 300, gif_work: 100000000 }
function gifValues(c) {
  return { gif_frames: c.gif_frames ?? gifEco.gif_frames, gif_work: c.gif_work ?? gifEco.gif_work }
}
const pending = computed(() => {
  const { mode, queue_size, wait_seconds } = draft
  const profile = mode === 'custom' ? draft : profiles.value.find(p => p.mode === mode)
  if (!profile) return null
  const { max_pixels, max_side, memory_mib } = profile
  return { mode, max_pixels, max_side, memory_mib, queue_size, wait_seconds, ...(gifEnabled.value ? gifValues(draft) : {}) }
})
const dirty = computed(() => current.value && (!pending.value ||
  Object.keys(pending.value).some(key => pending.value[key] !== (current.value.config[key] ?? gifEco[key]))))

const draftRevision = ref('')
const stale = computed(() => current.value && draftRevision.value !== current.value.revision)
const fields = computed(() => {
  const max = current.value.max_custom
  const custom = [
    { key: 'max_pixels', label: '总像素上限', min: 1, max: max.max_pixels },
    { key: 'max_side', label: '最长边 (px)', min: 1, max: max.max_side },
    { key: 'memory_mib', label: '内存 (MiB)', min: 64, max: max.memory_mib }
  ]
  return [
    ...(draft.mode === 'custom' ? custom : []),
    ...(gifEnabled.value ? [
      { key: 'gif_frames', label: 'GIF 帧数', min: 1, max: gifBalanced.gif_frames },
      { key: 'gif_work', label: 'GIF 累计画布像素', min: 1, max: gifBalanced.gif_work }
    ] : []),
    { key: 'queue_size', label: '排队数（0 不排队）', min: 0, max: 2 },
    { key: 'wait_seconds', label: '等待时间（秒）', min: 1, max: 30 }
  ]
})
const valid = computed(() => pending.value && fields.value.every(({ key, min, max }) => {
  const value = draft[key]
  return Number.isInteger(value) && value >= min && value <= max
}))
const canSave = computed(() => draftRevision.value && !stale.value && (dirty.value || current.value.invalid === true) && valid.value)

function reset() {
  Object.assign(draft, gifEco, current.value.config)
  draftRevision.value = current.value.revision
  error.value = message.value = ''
}
function restoreLegacy() {
  Object.assign(draft, gifEco, { mode: 'eco', queue_size: 2, wait_seconds: 2 })
}

const trial = reactive({ width: 1920, height: 1080, bytes: 1048576 })
const estimate = computed(() => {
  const { width, height, bytes } = trial
  if (![width, height, bytes].every(n => Number.isSafeInteger(n) && n > 0)) return null
  return Math.ceil((32 * width * height + 3 * bytes) / 1048576) + 16
})

function describe(c) {
  return `${labels[c.mode] || c.mode} · ${c.max_pixels.toLocaleString()} 像素 · 最长边 ${c.max_side} px · ${c.memory_mib} MiB · 队列 ${c.queue_size} · 等待 ${c.wait_seconds} 秒` + (gifEnabled.value ? ` · GIF ${gifValues(c).gif_frames} 帧 / ${gifValues(c).gif_work.toLocaleString()} 累计像素` : '')
}

async function request(body) {
  if (busy.value) return
  busy.value = true
  error.value = message.value = ''
  try {
    const data = await apiFetch(endpoint, body ? { method: 'PUT', body } : {})
    const keepDraft = !body && (dirty.value || stale.value)
    current.value = data
    if (!keepDraft) reset()
    if (body) message.value = '图片资源配置已保存'
  } catch (e) {
    error.value = e.message
  } finally {
    busy.value = false
  }
}
function load() { return request() }
function save() {
  if (!canSave.value) return
  return request({ config: pending.value, revision: draftRevision.value })
}
onMounted(load)
</script>

<template>
  <section class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl p-5 space-y-4 text-xs">
    <header class="flex items-center justify-between">
      <h3 class="font-bold text-sm">图片资源</h3>
      <button type="button" :disabled="busy" @click="load" class="text-indigo-600 dark:text-indigo-300">刷新状态</button>
    </header>
    <p v-if="error" role="alert" class="text-rose-600 dark:text-rose-400">{{ error }}</p>
    <p v-else-if="!current">正在加载图片资源配置…</p>
    <form v-if="current" @submit.prevent="save">
      <fieldset :disabled="busy" class="min-w-0 space-y-4">
        <div class="space-y-2 rounded-xl p-3 bg-slate-50 dark:bg-slate-800 leading-relaxed" aria-live="polite">
          <p v-if="current.invalid" role="alert" class="text-rose-600 dark:text-rose-400">图片资源配置无效，上传已暂停。节能配置仅为恢复草稿，保存后生效。</p>
          <p v-else><strong>实际生效：</strong>{{ describe(current.config) }}</p>
          <p>处理中 {{ current.active }} · 排队中 {{ current.waiting }} · 登录用户单图上限 {{ current.max_upload_size_mb }} MB · 游客 {{ current.guest_max_upload_mb }} MB</p>
          <p class="text-indigo-700 dark:text-indigo-300"><strong>待保存：</strong>{{ pending ? describe(pending) : '档位未开放' }}</p>
        </div>
        <div class="flex flex-wrap gap-4 items-center">
          <label v-for="p in profiles" :key="p.mode">
            <input type="radio" name="mode" v-model="draft.mode" :value="p.mode" />
            {{ labels[p.mode] || p.mode }}（{{ p.max_pixels / 10000 }} 万像素）
          </label>
          <span v-if="!profiles.some(p => p.mode === 'high')" class="text-slate-500 dark:text-slate-400">4000 万像素未开放</span>
          <label><input type="radio" name="mode" v-model="draft.mode" value="custom" /> 自定义</label>
        </div>
        <div v-if="gifEnabled" class="space-y-2 border-t border-slate-200 dark:border-slate-700 pt-3">
          <h4 class="font-semibold">GIF 动图（独立设置）</h4>
          <div class="flex flex-wrap gap-3 text-indigo-700 dark:text-indigo-300">
            <button type="button" @click="Object.assign(draft, gifEco)">节能 · 100 帧 / 2400 万</button>
            <button type="button" @click="Object.assign(draft, gifBalanced)">均衡 · 300 帧 / 1 亿</button>
          </div>
          <p>可直接自定义下方两项。累计画布像素 = 宽 × 高 × 帧数。仍受文件、画布（最多 800 万像素、最长边 4096）及内存预算限制。动图保留原文件，缩略图取首帧。</p>
        </div>
        <div class="grid sm:grid-cols-2 lg:grid-cols-3 gap-3">
          <label v-for="field in fields" :key="field.key">
            {{ field.label }} · {{ field.min }}–{{ field.max }}
            <input type="number" required step="1" :min="field.min" :max="field.max"
              :name="field.key" v-model.number="draft[field.key]" />
          </label>
        </div>
        <p v-if="stale" role="alert" class="text-amber-600 dark:text-amber-400">配置版本已变化，草稿已保留。请核对实际生效值，重置后重新编辑。</p>
        <p v-else-if="!valid" role="alert">请选择开放档位，并填写范围内的整数。</p>
        <div class="flex flex-wrap items-center gap-3">
          <button type="submit" :disabled="!canSave" class="px-4 py-2 rounded-xl bg-indigo-600 text-white disabled:opacity-50">{{ current.invalid && !dirty ? '恢复并保存节能配置' : '保存图片资源' }}</button>
          <button type="button" @click="reset">{{ current.invalid ? '重置为节能草稿' : '重置为生效值' }}</button>
          <button v-if="profiles.some(p => p.mode === 'eco')" type="button" @click="restoreLegacy">恢复旧版配置（节能）</button>
          <span role="status">{{ dirty ? '有未保存的修改' : message }}</span>
        </div>
      </fieldset>
    </form>
    <aside class="space-y-3 border-t border-slate-200 dark:border-slate-700 pt-4">
      <h4 class="font-semibold">内存试算（仅本地计算，不保存）</h4>
      <div class="grid grid-cols-2 sm:grid-cols-3 gap-3">
        <label>宽 (px)<input type="number" min="1" v-model.number="trial.width" /></label>
        <label>高 (px)<input type="number" min="1" v-model.number="trial.height" /></label>
        <label class="col-span-2 sm:col-span-1">文件字节数<input type="number" min="1" v-model.number="trial.bytes" /></label>
      </div>
      <output>{{ estimate === null ? '请输入正整数' : `预计占用 ${estimate} MiB` }}</output>
    </aside>
  </section>
</template>

<style scoped>
input[type="number"] {
  display: block;
  width: 100%;
  margin-top: .4rem;
  border: 1px solid #94a3b880;
  border-radius: .75rem;
  background: transparent;
  padding: .5rem .75rem;
}
</style>
