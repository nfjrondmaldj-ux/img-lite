<script setup>
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { Play, RefreshCw, ShieldAlert } from 'lucide-vue-next'
import { apiFetch, formatTime, notify } from '../api'
import { publicOrigin, updateSeconds } from '../origins'

const props = defineProps({
  active: Boolean, saving: Boolean, proxy: Object,
  siteUrl: String, imageBaseUrl: String, imageDomainMode: String
})
const emit = defineEmits(['open', 'save'])

// Keep trial values out of the shared settings submitted by the other tabs.
const site = publicOrigin(props.siteUrl)
const image = publicOrigin(props.imageBaseUrl)
const savedMode = props.imageDomainMode || 'off'
const locked = savedMode !== 'off'
const invalidBase = site === null || image === null
const form = reactive({
  site: site || '',
  image: image || '',
  imageMode: savedMode,
  verified: false,
  mode: props.proxy?.mode || 'direct',
  trusted: props.proxy?.trusted || '',
  header: props.proxy?.header || 'X-Real-IP'
})
const manual = computed(() => ['proxy', 'custom'].includes(form.mode))
const current = ref(null)
const preview = ref(null)
const cloudflare = ref(null)
const effectiveSite = ref('')
const busy = ref('')
const error = ref('')
const gate = reactive({ proof: '', first: '', second: '', chain_confirmed: false, backup_confirmed: false })
const result = ref('')
const sample = ref('')
let attempt = 0
watch(gate, () => { attempt++; result.value = '' }, { flush: 'sync' })
function resetGate() {
  attempt++
  result.value = ''
  sample.value = ''
  gate.proof = ''
  gate.chain_confirmed = false
  gate.backup_confirmed = false
}
async function verify() {
  if (busy.value || props.saving) return
  const id = ++attempt
  busy.value = 'verify'
  result.value = ''
  try {
    const data = await apiFetch('/api/app/admin/proxy/verify', { method: 'POST', body: { ...gate, mode: form.mode } })
    if (id === attempt && data?.passed === true) result.value = `本次检查通过：${data.first} / ${data.second}。仅代表当前生效配置，切换后仍须复查。`
  } catch (e) {
    if (id === attempt) result.value = `未通过：${e.message}`
  } finally { busy.value = '' }
}
const results = computed(() => [current.value, preview.value].filter(Boolean))
let revision = 0
watch(form, () => {
  resetGate()
  revision++
  preview.value = null
  if (form.mode === 'proxy' && form.header === 'CF-Connecting-IP') form.header = 'X-Real-IP'
}, { flush: 'sync' })

function candidate() {
  if (manual.value && !form.trusted.trim()) {
    notify('请填写直接上游的可信 IP 或网段', 'error')
    return null
  }
  return {
    mode: form.mode,
    trusted: manual.value ? form.trusted.trim() : '',
    header: manual.value ? form.header : form.mode === 'cloudflare' ? 'CF-Connecting-IP' : ''
  }
}

async function diagnose(action) {
  if (busy.value) return
  const body = action === 'preview' ? candidate() : {}
  if (!body) return
  resetGate()
  const version = revision
  busy.value = action
  error.value = ''
  preview.value = null
  try {
    const data = await apiFetch('/api/app/admin/proxy' + (action === 'read' ? '' : `/${action}`),
      action === 'read' ? {} : { method: 'POST', body })
    if (!data?.current || (action === 'preview' && !data.preview)) throw new Error()
    current.value = data.current
    if (action === 'read' && version === revision) sample.value = data.proof || ''
    effectiveSite.value = publicOrigin(data.site_url) || ''
    cloudflare.value = data.cloudflare
    if (action === 'preview' && version === revision) preview.value = data.preview
    if (action === 'cloudflare') notify('Cloudflare 官方网段已更新，请重新核对访客 IP')
  } catch {
    if (action === 'read') {
      current.value = null
      cloudflare.value = null
    }
    error.value = action === 'cloudflare' ? '网段更新失败，请核对上次有效网段并重试。'
      : action === 'preview' ? '试算失败，请检查代理模式、地址头和可信网段。' : '无法读取真实 IP 诊断，请重试。'
  } finally {
    busy.value = ''
  }
}

function save() {
  const site_url = publicOrigin(form.site)
  const image_base_url = publicOrigin(form.image)
  if (site_url === null || image_base_url === null) {
    return notify(`${site_url === null ? '站点' : '公开图片'}基址只能包含 HTTP(S) 协议、主机和可选端口`, 'error')
  }
  if (!['off', 'readonly', 'active'].includes(form.imageMode)) return notify('图片域名模式无效', 'error')
  if (locked && (site_url !== site || image_base_url !== image || form.imageMode === 'off')) {
    return notify('为保留历史链接，不能更改两项基址或关闭图片入口。请切回只读。', 'error')
  }
  const activating = form.imageMode === 'active' && savedMode !== 'active'
  if (activating && (savedMode !== 'readonly' || !form.verified)) {
    return notify('请先保存只读模式，并确认已通过真实域名验证', 'error')
  }
  if (form.imageMode !== 'off') {
    if (!site_url || !image_base_url) return notify('请填写站点基址和公开图片基址', 'error')
    const main = new URL(site_url)
    const images = new URL(image_base_url)
    if (main.hostname === images.hostname) return notify('图片站和主站必须使用不同的主机名，仅更换端口无效', 'error')
    if (main.protocol === 'https:' && images.protocol !== 'https:') return notify('主站使用 HTTPS 时，图片站也必须使用 HTTPS', 'error')
  }
  if (((site === null && !site_url) || (image === null && !image_base_url)) &&
      !confirm('原基址格式无效且已隐藏。确认清空未重新填写的无效基址？')) return
  const proxy = candidate()
  if (proxy) emit('save', {
    site_url, image_base_url, image_domain_mode: form.imageMode, proxy,
    ...(activating ? { image_domain_verified: true } : {})
  })
}

watch(() => props.proxy, () => { revision++; resetGate(); diagnose('read') })
watch(() => props.active, resetGate)
onMounted(() => diagnose('read'))
</script>

<template>
  <div v-if="current?.warning || cloudflare?.warning || error || invalidBase" role="alert" class="flex flex-wrap items-center gap-3 p-4 rounded-2xl bg-amber-50 dark:bg-amber-950/30 border border-amber-200 dark:border-amber-800/60 text-xs text-amber-800 dark:text-amber-300">
    <ShieldAlert class="w-4 h-4 shrink-0" />
    <div class="flex-1 min-w-40 leading-relaxed">
      <p v-if="current?.warning"><b>升级后请核对真实 IP：</b>{{ current.warning }}。请按实际代理链试算，避免访客共用限额或被误封。</p>
      <p v-if="invalidBase">升级前的{{ site === null ? '站点' : '' }}{{ site === null && image === null ? '和' : '' }}{{ image === null ? '公开图片' : '' }}基址格式无效，已隐藏。请重新填写。</p>
      <p v-if="cloudflare?.warning">{{ cloudflare.warning }}</p>
      <p v-if="error">{{ error }}</p>
    </div>
    <button v-if="!active" type="button" class="font-semibold underline py-2" @click="emit('open')">前往诊断</button>
  </div>

  <form v-if="active" @submit.prevent="save" class="space-y-5 text-xs leading-relaxed">
    <section class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-4 sm:p-6 space-y-4">
      <h3 class="font-bold text-sm">真实 IP 与可信代理</h3>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <label>访问模式
          <select v-model="form.mode" name="proxy_mode" class="mt-1 w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
            <option value="direct">直连（默认）</option>
            <option value="proxy">普通反代（Nginx / Caddy）</option>
            <option value="cloudflare">Cloudflare 直回源</option>
            <option value="custom">自定义代理</option>
          </select>
        </label>
        <label v-if="manual">客户端地址头
          <select v-model="form.header" name="proxy_header" class="mt-1 w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
            <option value="X-Real-IP">X-Real-IP（覆盖）</option>
            <option value="X-Forwarded-For">X-Forwarded-For（逐跳）</option>
            <option v-if="form.mode === 'custom'" value="CF-Connecting-IP">CF-Connecting-IP（覆盖）</option>
          </select>
        </label>
      </div>
      <p v-if="form.mode === 'direct'" class="text-slate-500 dark:text-slate-400">无反代或 Cloudflare 仅做 DNS 解析时使用连接地址，忽略转发头。若还有普通反代，只信实际反代。</p>
      <p v-else-if="form.mode === 'cloudflare'" class="text-slate-500 dark:text-slate-400">仅当 Cloudflare 直接连接图床时选用。先核验官方 IPv4 / IPv6 网段，再采信 CF-Connecting-IP。</p>
      <template v-else>
        <label class="block">可信代理 IP / CIDR（IPv4、IPv6）<span class="block text-slate-500 dark:text-slate-400">每行一个或用逗号分隔</span>
          <textarea v-model="form.trusted" name="proxy_trusted" required rows="3" placeholder="192.0.2.10&#10;2001:db8::10/128" class="mt-1 w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800"></textarea>
        </label>
        <p class="text-slate-500 dark:text-slate-400">只填实际代理，不要信任整个内网。{{ form.header === 'X-Forwarded-For' ? '从直接上游开始，从右向左逐跳核对，遇到首个不可信地址即停止。' : '反代必须清除访客自报的同名头，用核验后的单个 IP 覆盖。' }}</p>
      </template>
      <p class="rounded-xl p-3 bg-indigo-50 dark:bg-indigo-950/40 text-indigo-700 dark:text-indigo-300">Cloudflare → Nginx / Caddy → 图床：选普通反代。由反代核验 Cloudflare 官方网段，清除不可信来头并重写地址头；图床只信该反代。关闭或更换 CDN 后请移除失效信任并重新验证。</p>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span v-if="cloudflare" class="text-slate-500 dark:text-slate-400">Cloudflare 官方网段：{{ cloudflare.count }} 条 · {{ cloudflare?.updated_at ? formatTime(updateSeconds(cloudflare.updated_at)) : '内置列表' }}</span>
        <button type="button" :disabled="!!busy || saving" @click="diagnose('cloudflare')" class="py-2 text-indigo-600 dark:text-indigo-400 font-medium disabled:opacity-50">{{ busy === 'cloudflare' ? '更新中…' : '立即更新网段' }}</button>
      </div>
    </section>

    <section class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-4 sm:p-6 space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="font-bold text-sm">真实 IP 诊断</h3>
        <div class="flex flex-wrap gap-2">
          <button type="button" :disabled="!!busy || saving" @click="diagnose('read')" class="inline-flex items-center gap-1 px-3 py-2 rounded-xl bg-slate-100 dark:bg-slate-800 disabled:opacity-50">
            <RefreshCw class="w-3.5 h-3.5" /> {{ busy === 'read' ? '读取中…' : '刷新诊断' }}
          </button>
          <button type="button" :disabled="!!busy || saving" @click="diagnose('preview')" class="inline-flex items-center gap-1 px-3 py-2 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 disabled:opacity-50">
            <Play class="w-3.5 h-3.5" /> {{ busy === 'preview' ? '试算中…' : '试算（不保存）' }}
          </button>
        </div>
      </div>
      <div aria-live="polite" class="grid grid-cols-1 gap-3" :class="{ 'sm:grid-cols-2': preview }">
        <div v-for="(result, i) in results" :key="i" class="p-3 rounded-xl bg-slate-50 dark:bg-slate-800 space-y-1">
          <h4 class="font-semibold">{{ i ? '试算结果（未生效）' : '当前生效' }}</h4>
          <p>直连对端：<code class="break-all">{{ result.peer || '—' }}</code>（{{ result.trusted ? '可信代理' : '未信任代理头' }}）</p>
          <p>采信来源：{{ result.source }}</p>
          <p>最终访客 IP：<code class="font-bold break-all">{{ result.ip || '—' }}</code></p>
          <p :class="result.warning ? 'text-amber-700 dark:text-amber-300' : 'text-slate-500 dark:text-slate-400'">告警 / 回退原因：{{ result.warning || '无' }}</p>
        </div>
      </div>
      <p v-if="preview" class="font-medium">试算对比：访客 IP {{ current.ip === preview.ip ? '不变' : '变化' }}，采信来源{{ current.source === preview.source ? '不变' : '变化' }}。</p>
      <p class="text-slate-500 dark:text-slate-400">单次诊断不代表验收通过。切换前请从两个已知且不同的公网出口，经真实入口分别核对预期 IP、最终访客 IP 与按 IP 限流的识别结果。未验证或结果不符时，不得切换生产流量。</p>
    </section>

    <section class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-4 sm:p-6 space-y-3">
      <h3 class="font-bold text-sm">对外域名</h3>
      <p v-if="current" class="break-all">当前站点基址：{{ effectiveSite || '未确定，使用相对链接' }}</p>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <label>站点基址（分享、API 与机器人链接）
          <input v-model="form.site" type="url" name="site_url" :readonly="locked" placeholder="https://img.example.com" class="mt-1 w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 read-only:text-slate-500 dark:read-only:text-slate-400" />
        </label>
        <label>公开图片基址（关闭时可留空）
          <input v-model="form.image" type="url" name="image_base_url" :readonly="locked" placeholder="https://cdn.example.com" class="mt-1 w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 read-only:text-slate-500 dark:read-only:text-slate-400" />
        </label>
      </div>
      <p v-if="!locked" class="text-slate-500 dark:text-slate-400">仅填写 HTTP(S) 协议、主机与可选端口，不含凭据、子路径、查询参数或片段。独立图片域名须与主站使用不同的主机名；主站使用 HTTPS 时，图片站也须使用 HTTPS。</p>
      <p v-else class="text-slate-500 dark:text-slate-400">为保留历史链接，两项基址已锁定，图片入口不能关闭。要停止生成图片域名外链，请切回只读并保存。</p>
      <label class="block">独立图片域名
        <select v-model="form.imageMode" name="image_domain_mode" class="mt-1 w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
          <option value="off" :disabled="locked">关闭 · 沿用单域名</option>
          <option value="readonly">只读 · 保留图片访问，不生成新外链</option>
          <option value="active" :disabled="savedMode === 'off'">启用 · 生成公开图片外链</option>
        </select>
      </label>
      <p class="text-slate-500 dark:text-slate-400">启用后，公开原图和缩略图使用独立图片域名。已配置存储直链（direct）时，公开原图仍优先使用存储直链。私有图片和授权分享仍走主站。</p>
      <p v-if="!locked" class="text-slate-500 dark:text-slate-400">仅填写图片基址不会启用。请先核对两项基址，保存为只读后基址将锁定。通过真实域名验证后再启用。</p>
      <label v-if="savedMode === 'readonly'" class="flex items-start gap-2 rounded-xl p-3 bg-indigo-50 dark:bg-indigo-950/40 text-indigo-700 dark:text-indigo-300">
        <input v-model="form.verified" name="image_domain_verified" type="checkbox" :required="form.imageMode === 'active'" class="mt-0.5 accent-indigo-600" />
        启用前确认：我已通过真实图片域名核对证书和回源对端，验证公开原图与缩略图可读、私有图不可读，且无法访问后台、登录、上传和 API，浏览器不发送主站登录 Cookie。
      </label>
    </section>
    <button type="submit" :disabled="!!busy || saving" class="px-6 py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white font-semibold shadow-md shadow-indigo-600/20 disabled:opacity-50">{{ saving ? '保存中…' : '保存代理与域名' }}</button>
  </form>

    <section v-if="active" class="rounded-2xl p-4 sm:p-6 border border-slate-200 dark:border-slate-800 space-y-3 text-xs leading-relaxed">
      <h3 class="font-bold text-sm">切换验收 · 只读</h3>
      <p>先保存候选实例配置。出口 A 刷新诊断、记录采样；保持页面打开，10 分钟内切换到出口 B，填写独立确认的公网地址后验收。只检查已生效的设置，不使用试算值。</p>
      <button type="button" class="text-indigo-600 dark:text-indigo-400 disabled:opacity-50" :disabled="!sample || !!busy || saving" @click="gate.proof = sample">{{ gate.proof ? '已记录出口 A，请切换网络（不要刷新页面）' : sample ? '记录当前采样为出口 A' : '暂无合格采样，请检查告警和公网地址并刷新诊断' }}</button>
      <div class="grid sm:grid-cols-2 gap-3">
        <label v-for="key in ['first','second']" :key="key">预期出口 {{ key === 'first' ? 'A' : 'B' }}
          <input v-model.trim="gate[key]" class="mt-1 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-transparent p-2" />
        </label>
      </div>
      <label class="block"><input v-model="gate.chain_confirmed" type="checkbox" /> 已核实真实链路，使用小黄云时接收其连接的一层已校验官方网段</label>
      <label class="block"><input v-model="gate.backup_confirmed" type="checkbox" /> 已备份配置和数据并准备回退</label>
      <button type="button" :disabled="!!busy || saving || !gate.proof" class="px-3 py-2 bg-indigo-600 text-white rounded-xl disabled:opacity-50" @click="verify">从出口 B 验收</button>
      <p role="status" class="break-all">{{ result || '未通过验收，不得切换流量。' }}</p>
    </section>
</template>
