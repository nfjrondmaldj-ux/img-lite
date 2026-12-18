<script setup>
import { onMounted, reactive, ref } from 'vue'
import {
  Settings, Network, ShieldAlert, MailCheck, Send, HardDrive, Users, Database,
  Plus, Trash2, CheckCircle2, Download, RefreshCw, Copy, Edit3, Play
} from 'lucide-vue-next'
import { apiFetch, copyText, formatBytes, formatTime, notify } from '../api'
import NetworkSettings from './NetworkSettings.vue'
import ImageResources from './ImageResources.vue'

const emit = defineEmits(['settingsUpdated'])
const subTab = ref('general')
const settingsReady = ref(false)
const networkRevision = ref('')
const saving = ref(false)

// 1. Unified SystemSettings State
const cfg = reactive({
  site_name: '',
  site_url: '',
  image_base_url: '',
  image_domain_mode: 'off',
  proxy: { mode: 'direct', trusted: '', header: '' },
  allow_guest_upload: false,
  allow_register: false,
  require_invite: true,
  original_upload_policy: 'whitelist',
  default_quota_mb: 2048,
  max_upload_size_mb: 100,
  path_template: '{Y}/{m}/{d}/{uniq}',
  convert_to_webp: true,
  image_quality: 85,

  watermark_enabled: false,
  watermark_type: 'text',
  watermark_text: '',
  watermark_position: 'bottom-right',
  watermark_opacity: 65,
  watermark_size: 24,
  watermark_color: '#ffffff',

  hotlink_mode: 'off',
  hotlink_allow_empty: true,
  hotlink_domains: '',

  guest_max_upload_mb: 5,
  guest_per_min_limit: 5,
  guest_per_day_limit: 30,
  guest_expire_days: 0,
  blocked_ips: '',

  block_qrcode_scope: 'off',
  ai_mod_scope: 'off',
  ai_mod_endpoint: 'https://api.openai.com/v1',
  ai_mod_api_key: '',
  ai_mod_model: 'gpt-4o-mini',
  ai_mod_prompt: '',
  ai_mod_fail_open: true,

  captcha_provider: 'builtin',
  captcha_on_register: true,
  captcha_on_guest_upload: false,
  turnstile_site_key: '',
  turnstile_secret_key: '',

  email_verify_required: false,
  email_allowed_domains: '',
  smtp_host: '',
  smtp_port: 465,
  smtp_user: '',
  smtp_pass: '',
  smtp_from: '',
  smtp_tls_mode: 'ssl',

  tg_bot_enabled: false,
  tg_bot_token: ''
})

const hasWatermarkLogo = ref(false)
const tgStatus = reactive({ running: false, bot_username: '', last_error: '' })
const testingAI = ref(false)
const testingSMTP = ref(false)
const smtpTestRecipient = ref('')

async function loadSettings() {
  try {
    const res = await apiFetch('/api/app/admin/settings')
    Object.assign(cfg, res.settings)
    networkRevision.value = res.network_revision
    settingsReady.value = true
    hasWatermarkLogo.value = res.has_watermark_logo
    if (res.tg_status) Object.assign(tgStatus, res.tg_status)
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function saveSettings(network = {}) {
  if (!settingsReady.value) return notify('请等待设置加载完成，加载失败请刷新页面', 'error')
  if (saving.value) return
  saving.value = true
  try {
    const { proxy, site_url, image_base_url, image_domain_mode, image_domain_verified, image_resources, ...general } = cfg
    const body = { ...(network.proxy ? network : general), network_revision: networkRevision.value }
    const res = await apiFetch('/api/app/admin/settings', { method: 'PUT', body })
    networkRevision.value = res.network_revision
    if (network.proxy) {
      const saved = res.settings
      Object.assign(cfg, {
        proxy: saved.proxy, site_url: saved.site_url, image_base_url: saved.image_base_url,
        image_domain_mode: saved.image_domain_mode || 'off'
      })
    } else Object.assign(cfg, res.settings)
    if (res.tg_status) Object.assign(tgStatus, res.tg_status)
    notify(network.proxy ? '代理与域名已保存，请重新核对真实 IP' : '配置已保存并立即生效')
    emit('settingsUpdated')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function testAIMod() {
  testingAI.value = true
  try {
    const res = await apiFetch('/api/app/admin/test-aimod', { method: 'POST', body: cfg })
    notify(res.message || 'AI 审核接口连通测试成功！')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    testingAI.value = false
  }
}

async function testSMTP() {
  testingSMTP.value = true
  try {
    const res = await apiFetch('/api/app/admin/test-smtp', {
      method: 'POST',
      body: { to_email: smtpTestRecipient.value, settings: cfg }
    })
    notify(res.message || '测试邮件发送成功！')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    testingSMTP.value = false
  }
}

async function uploadLogo(e) {
  const f = e.target.files?.[0]
  if (!f) return
  const fd = new FormData()
  fd.append('file', f)
  try {
    await apiFetch('/api/app/admin/watermark-logo', { method: 'POST', body: fd })
    hasWatermarkLogo.value = true
    notify('PNG 水印图标上传成功')
  } catch (err) {
    notify(err.message, 'error')
  }
}

// Storage Strategies
const strategies = ref([])
const showStModal = ref(false)
const testingSt = ref(false)
const stForm = reactive({
  id: 0,
  name: '',
  driver: 'local',
  url_mode: 'proxy',
  custom_domain: '',
  is_default: false,
  admin_only: false,
  config: {}
})

async function loadStrategies() {
  try {
    strategies.value = await apiFetch('/api/app/admin/strategies')
  } catch (e) {
    notify(e.message, 'error')
  }
}

function openNewStrategy() {
  Object.assign(stForm, {
    id: 0,
    name: '',
    driver: 's3',
    url_mode: 'proxy',
    custom_domain: '',
    is_default: false,
    admin_only: false,
    config: {
      local_root: '/data/uploads',
      region: 'auto',
      force_path_style: false,
      sftp_port: 22,
      sftp_auth_type: 'password',
      sftp_root: '/var/uploads'
    }
  })
  showStModal.value = true
}

function openEditStrategy(st) {
  Object.assign(stForm, {
    id: st.id,
    name: st.name,
    driver: st.driver,
    url_mode: st.url_mode || 'proxy',
    custom_domain: st.custom_domain || '',
    is_default: st.is_default,
    admin_only: st.admin_only,
    config: { ...(st.config || {}) }
  })
  showStModal.value = true
}

async function testStrategy() {
  testingSt.value = true
  try {
    const res = await apiFetch('/api/app/admin/strategies/test', { method: 'POST', body: stForm })
    notify(res.message || '连通性测试通过！')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    testingSt.value = false
  }
}

async function saveStrategy() {
  try {
    await apiFetch('/api/app/admin/strategies', { method: 'POST', body: stForm })
    notify('存储策略已保存')
    showStModal.value = false
    await loadStrategies()
    emit('settingsUpdated')
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function deleteStrategy(st) {
  if (!confirm(`确定删除存储策略「${st.name}」吗？`)) return
  try {
    await apiFetch(`/api/app/admin/strategies/${st.id}`, { method: 'DELETE' })
    notify('存储策略已删除')
    await loadStrategies()
    emit('settingsUpdated')
  } catch (e) {
    notify(e.message, 'error')
  }
}

// Users & Invites
const users = ref([])
const invites = ref([])
const newUser = reactive({ username: '', email: '', password: '', role: 'user', quota_mb: 2048, allow_original: false })
const editUserModal = ref(false)
const editUserForm = reactive({ id: 0, username: '', role: 'user', status: 'active', quota_mb: 2048, allow_original: false, new_password: '' })
const invForm = reactive({ quota_mb: 2048, max_uses: 1, expire_days: 7 })

async function loadUsersInvites() {
  try {
    const [u, inv] = await Promise.all([
      apiFetch('/api/app/admin/users'),
      apiFetch('/api/app/admin/invites')
    ])
    users.value = u || []
    invites.value = inv || []
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function createUser() {
  try {
    await apiFetch('/api/app/admin/users', { method: 'POST', body: newUser })
    newUser.username = ''
    newUser.email = ''
    newUser.password = ''
    notify('子账号已创建')
    loadUsersInvites()
  } catch (e) {
    notify(e.message, 'error')
  }
}

function openEditUser(u) {
  Object.assign(editUserForm, {
    id: u.id,
    username: u.username,
    role: u.role,
    status: u.status,
    quota_mb: Math.round((u.quota_bytes || 0) / 1048576),
    allow_original: !!u.allow_original,
    new_password: ''
  })
  editUserModal.value = true
}

async function saveEditUser() {
  try {
    await apiFetch(`/api/app/admin/users/${editUserForm.id}`, { method: 'PUT', body: editUserForm })
    notify('用户信息已更新')
    editUserModal.value = false
    loadUsersInvites()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function removeUser(u) {
  if (!confirm(`确定删除用户「${u.username}」吗？`)) return
  try {
    await apiFetch(`/api/app/admin/users/${u.id}`, { method: 'DELETE' })
    notify('用户已删除')
    loadUsersInvites()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function createInvite() {
  try {
    const ic = await apiFetch('/api/app/admin/invites', { method: 'POST', body: invForm })
    await copyText(ic.code, `邀请码 ${ic.code} 已生成并自动复制`)
    loadUsersInvites()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function removeInvite(id) {
  await apiFetch(`/api/app/admin/invites/${id}`, { method: 'DELETE' })
  loadUsersInvites()
}

// Database Migration & Backup
const dbInfo = ref({ driver: 'sqlite' })
const migrating = ref(false)
const mysqlForm = reactive({ host: '127.0.0.1', port: 3306, database: 'img_lite', user: 'root', password: '' })

async function loadDBInfo() {
  try {
    dbInfo.value = await apiFetch('/api/app/admin/db-info')
  } catch (_) {}
}

async function runMySQLMigration() {
  if (!confirm('确认将当前 SQLite 的全部表数据无损迁移至目标 MySQL 并热切换数据库引擎吗？（迁移前建议先下载一次快照备份）')) return
  migrating.value = true
  try {
    await apiFetch('/api/app/admin/migrate-mysql', { method: 'POST', body: mysqlForm })
    notify('已成功无损热迁移并切换至 MySQL 引擎！')
    await loadDBInfo()
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    migrating.value = false
  }
}

onMounted(() => {
  loadSettings()
  loadStrategies()
  loadUsersInvites()
  loadDBInfo()
})
</script>

<template>
  <div class="space-y-5">
    <!-- Admin Sub-navigation -->
    <div class="flex flex-wrap items-center gap-1.5 bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-2 shadow-2xs">
      <button @click="subTab = 'general'" :class="subTab === 'general' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <Settings class="w-3.5 h-3.5" /> 基础 · 水印 · 防盗链
      </button>
      <button @click="subTab = 'resources'" :class="subTab === 'resources' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <HardDrive class="w-3.5 h-3.5" /> 图片资源
      </button>
      <button @click="subTab = 'network'" :class="subTab === 'network' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <Network class="w-3.5 h-3.5" /> 代理与域名
      </button>
      <button @click="subTab = 'moderation'" :class="subTab === 'moderation' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <ShieldAlert class="w-3.5 h-3.5" /> 游客防刷 & 鉴黄鉴广告
      </button>
      <button @click="subTab = 'auth_mail'" :class="subTab === 'auth_mail' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <MailCheck class="w-3.5 h-3.5" /> 验证码 & 邮箱注册
      </button>
      <button @click="subTab = 'telegram'" :class="subTab === 'telegram' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <Send class="w-3.5 h-3.5" /> Telegram 机器人
      </button>
      <button @click="subTab = 'strategies'" :class="subTab === 'strategies' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <HardDrive class="w-3.5 h-3.5" /> 存储策略
      </button>
      <button @click="subTab = 'users'" :class="subTab === 'users' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <Users class="w-3.5 h-3.5" /> 用户与邀请码
      </button>
      <button @click="subTab = 'database'" :class="subTab === 'database' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'" class="px-3 py-2 rounded-xl text-xs font-medium inline-flex items-center gap-1.5 transition">
        <Database class="w-3.5 h-3.5" /> 迁库与备份
      </button>
    </div>

    <NetworkSettings v-if="settingsReady" :key="networkRevision" :active="subTab === 'network'" :saving="saving"
      :proxy="cfg.proxy" :site-url="cfg.site_url" :image-base-url="cfg.image_base_url" :image-domain-mode="cfg.image_domain_mode"
      @open="subTab = 'network'" @save="saveSettings" />

    <ImageResources v-if="subTab === 'resources'" />

    <!-- 1. General / Watermark / Hotlink -->
    <form v-if="subTab === 'general'" @submit.prevent="saveSettings()" class="space-y-5">
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <h3 class="font-bold text-sm">站点基础与原图权限</h3>
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-4 text-xs">
          <div>
            <label class="block text-slate-500 mb-1">站点名称</label>
            <input v-model="cfg.site_name" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">外链路径命名模板（支持 {Y} {m} {d} {uniq} {md5} {origin}）</label>
            <input v-model="cfg.path_template" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block text-slate-500 mb-1">登录用户单图上限 (MB)</label>
              <input v-model.number="cfg.max_upload_size_mb" type="number" min="1" max="100" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
            <div>
              <label class="block text-slate-500 mb-1">新用户默认配额 (MB)</label>
              <input v-model.number="cfg.default_quota_mb" type="number" min="0" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
          </div>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-4 pt-2 border-t border-slate-100 dark:border-slate-800 text-xs">
          <div>
            <label class="block text-slate-500 mb-1">无损原图直传权限（游客无论何时均强制转 WebP 压缩）</label>
            <select v-model="cfg.original_upload_policy" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="whitelist">管理员 + 指定授权用户可传无损原图（推荐）</option>
              <option value="all_users">所有已登录注册用户均可传无损原图</option>
              <option value="admin_only">仅管理员可传无损原图</option>
            </select>
          </div>
          <div class="flex flex-wrap items-center gap-4 pt-4">
            <label class="inline-flex items-center gap-2 cursor-pointer">
              <input type="checkbox" v-model="cfg.allow_guest_upload" class="accent-indigo-600" />
              <span>开启游客上传</span>
            </label>
            <label class="inline-flex items-center gap-2 cursor-pointer">
              <input type="checkbox" v-model="cfg.allow_register" class="accent-indigo-600" />
              <span>开放注册</span>
            </label>
            <label class="inline-flex items-center gap-2 cursor-pointer">
              <input type="checkbox" v-model="cfg.require_invite" class="accent-indigo-600" />
              <span>注册需邀请码</span>
            </label>
          </div>
        </div>
      </div>

      <!-- Image Processing & Watermark -->
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <h3 class="font-bold text-sm">WebP 压缩与水印配置</h3>
        <div class="grid grid-cols-1 sm:grid-cols-3 gap-4 text-xs items-center">
          <label class="inline-flex items-center gap-2 cursor-pointer">
            <input type="checkbox" v-model="cfg.convert_to_webp" class="accent-indigo-600" />
            <span>默认自动转 WebP（自动保护动态 GIF）</span>
          </label>
          <div>
            <label class="block text-slate-500 mb-1">压缩质量 (1-100，推荐 82-88)：{{ cfg.image_quality }}</label>
            <input v-model.number="cfg.image_quality" type="range" min="40" max="100" class="w-full accent-indigo-600" />
          </div>
          <label class="inline-flex items-center gap-2 cursor-pointer">
            <input type="checkbox" v-model="cfg.watermark_enabled" class="accent-indigo-600" />
            <span>默认开启上传水印</span>
          </label>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-3 gap-4 text-xs pt-2 border-t border-slate-100 dark:border-slate-800">
          <div>
            <label class="block text-slate-500 mb-1">水印类型</label>
            <select v-model="cfg.watermark_type" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="text">文字水印（支持中文）</option>
              <option value="image">PNG 透明图标水印</option>
            </select>
          </div>

          <div v-if="cfg.watermark_type === 'text'">
            <label class="block text-slate-500 mb-1">水印文字内容</label>
            <input v-model="cfg.watermark_text" placeholder="例如：@论坛ID" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div v-else>
            <label class="block text-slate-500 mb-1">上传 PNG 水印图 {{ hasWatermarkLogo ? '(已上传)' : '(未上传)' }}</label>
            <input type="file" accept="image/png" @change="uploadLogo" class="w-full text-xs" />
          </div>

          <div>
            <label class="block text-slate-500 mb-1">水印位置</label>
            <select v-model="cfg.watermark_position" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="bottom-right">右下角</option>
              <option value="bottom-left">左下角</option>
              <option value="bottom-center">底部居中</option>
              <option value="top-right">右上角</option>
              <option value="top-left">左上角</option>
              <option value="center">正中央</option>
            </select>
          </div>

          <div>
            <label class="block text-slate-500 mb-1">不透明度 (%)：{{ cfg.watermark_opacity }}%</label>
            <input v-model.number="cfg.watermark_opacity" type="range" min="10" max="100" class="w-full accent-indigo-600" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">{{ cfg.watermark_type === 'text' ? '基础字号 (px)' : '图标宽度占比 (%)' }}</label>
            <input v-model.number="cfg.watermark_size" type="number" min="8" max="120" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div v-if="cfg.watermark_type === 'text'">
            <label class="block text-slate-500 mb-1">文字颜色 (Hex)</label>
            <input v-model="cfg.watermark_color" placeholder="#ffffff" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>
      </div>

      <!-- Referer Anti-Hotlink -->
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <h3 class="font-bold text-sm">Referer 防盗链保护</h3>
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-4 text-xs items-center">
          <div>
            <label class="block text-slate-500 mb-1">防盗链模式</label>
            <select v-model="cfg.hotlink_mode" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="off">关闭防盗链（任意论坛均可引用显示）</option>
              <option value="whitelist">白名单模式（仅允许下方列出的论坛域名引用）</option>
              <option value="blacklist">黑名单模式（拦截下方列出的恶意盗链域名）</option>
            </select>
          </div>
          <label class="inline-flex items-center gap-2 cursor-pointer pt-4">
            <input type="checkbox" v-model="cfg.hotlink_allow_empty" class="accent-indigo-600" />
            <span>允许空 Referer（浏览器地址栏直接打开或客户端预览）</span>
          </label>
        </div>
        <div v-if="cfg.hotlink_mode !== 'off'" class="text-xs">
          <label class="block text-slate-500 mb-1">域名列表（每行一个，支持泛域名如 *.example.com）</label>
          <textarea v-model="cfg.hotlink_domains" rows="3" placeholder="nodeseek.com&#10;linux.do&#10;v2ex.com" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800"></textarea>
        </div>
      </div>

      <button type="submit" class="px-6 py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-semibold shadow-md shadow-indigo-600/20">
        保存设置
      </button>
    </form>

    <!-- 2. Guest Rate Limits & Content Moderation (QR + AI Vision) -->
    <form v-else-if="subTab === 'moderation'" @submit.prevent="saveSettings()" class="space-y-5">
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <h3 class="font-bold text-sm">游客防刷配额、自动清盘与 IP 黑名单</h3>
        <div class="grid grid-cols-1 sm:grid-cols-4 gap-4 text-xs">
          <div>
            <label class="block text-slate-500 mb-1">游客单图上限 (MB)</label>
            <input v-model.number="cfg.guest_max_upload_mb" type="number" min="1" max="100" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">单 IP 每分钟上限 (张，0不限)</label>
            <input v-model.number="cfg.guest_per_min_limit" type="number" min="0" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">单 IP 每日上限 (张，0不限)</label>
            <input v-model.number="cfg.guest_per_day_limit" type="number" min="0" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">游客图片保留天数 (0永久)</label>
            <input v-model.number="cfg.guest_expire_days" type="number" min="0" placeholder="0=永久，如填30自动清盘" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>
        <div class="text-xs">
          <label class="block text-slate-500 mb-1">禁止上传的 IP 黑名单（每行一个 IP 或 CIDR 网段，也可在图库详情一键封禁）</label>
          <textarea v-model="cfg.blocked_ips" rows="2" placeholder="198.51.100.23&#10;203.0.113.0/24" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800"></textarea>
        </div>
      </div>

      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 class="font-bold text-sm">双层内容安全审核（防二维码引流贴片 + 云端 AI 鉴黄鉴广告）</h3>
            <p class="text-xs text-slate-500 mt-0.5">本地二维码检测零内存毫秒级拦截；云端多模态视觉接口支持任意 OpenAI 兼容端点（如 Gemini / SiliconFlow / OpenAI），不占本机内存。</p>
          </div>
          <button type="button" :disabled="testingAI" @click="testAIMod" class="px-3.5 py-1.5 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20 text-xs font-medium inline-flex items-center gap-1">
            <Play class="w-3.5 h-3.5" /> {{ testingAI ? '测试中...' : '测试 AI 审核接口' }}
          </button>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-4 text-xs">
          <div>
            <label class="block text-slate-500 mb-1">本地二维码拦截范围（秒杀赌博/引流群贴片广告）</label>
            <select v-model="cfg.block_qrcode_scope" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="off">关闭二维码拦截</option>
              <option value="guest">仅拦截游客上传的二维码图片（推荐）</option>
              <option value="non_admin">拦截游客 + 普通注册用户（管理员免审）</option>
            </select>
          </div>
          <div>
            <label class="block text-slate-500 mb-1">云端 AI 视觉鉴黄 & 鉴广告范围</label>
            <select v-model="cfg.ai_mod_scope" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="off">关闭云端 AI 审核</option>
              <option value="guest">仅审核游客上传（推荐，省额度）</option>
              <option value="non_admin">审核游客 + 普通注册用户（管理员免审）</option>
            </select>
          </div>
        </div>

        <div v-if="cfg.ai_mod_scope !== 'off'" class="grid grid-cols-1 sm:grid-cols-3 gap-3.5 text-xs pt-2 border-t border-slate-100 dark:border-slate-800">
          <div>
            <label class="block text-slate-500 mb-1">OpenAI 兼容接口 Base URL</label>
            <input v-model="cfg.ai_mod_endpoint" placeholder="https://api.openai.com/v1" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">多模态视觉模型名称</label>
            <input v-model="cfg.ai_mod_model" placeholder="gpt-4o-mini / gemini-2.0-flash" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">API Key</label>
            <input v-model="cfg.ai_mod_api_key" type="password" placeholder="sk-..." class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div class="sm:col-span-3">
            <label class="block text-slate-500 mb-1">审核规则提示词（要求返回 {"safe":true/false,"reason":"..."}）</label>
            <textarea v-model="cfg.ai_mod_prompt" rows="4" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800"></textarea>
          </div>
          <div class="sm:col-span-3">
            <label class="inline-flex items-center gap-2 cursor-pointer">
              <input type="checkbox" v-model="cfg.ai_mod_fail_open" class="accent-indigo-600" />
              <span>当上游 AI 接口超时或额度耗尽时暂时放行（取消勾选则严格拒绝上传）</span>
            </label>
          </div>
        </div>
      </div>

      <button type="submit" class="px-6 py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-semibold shadow-md shadow-indigo-600/20">
        保存防刷与审核策略
      </button>
    </form>

    <!-- 3. Captcha & SMTP Email Verification -->
    <form v-else-if="subTab === 'auth_mail'" @submit.prevent="saveSettings()" class="space-y-5">
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <h3 class="font-bold text-sm">人机验证码（防脚本批量刷注册 / 刷游客上传）</h3>
        <div class="grid grid-cols-1 sm:grid-cols-3 gap-4 text-xs items-center">
          <div>
            <label class="block text-slate-500 mb-1">验证码驱动</label>
            <select v-model="cfg.captcha_provider" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="builtin">内置零配置图形验证码（推荐，开箱即用）</option>
              <option value="turnstile">Cloudflare Turnstile 无感验证</option>
              <option value="off">关闭人机验证码</option>
            </select>
          </div>
          <label class="inline-flex items-center gap-2 cursor-pointer pt-4">
            <input type="checkbox" v-model="cfg.captcha_on_register" class="accent-indigo-600" />
            <span>注册账号时启用验证码</span>
          </label>
          <label class="inline-flex items-center gap-2 cursor-pointer pt-4">
            <input type="checkbox" v-model="cfg.captcha_on_guest_upload" class="accent-indigo-600" />
            <span>游客网页上传前启用验证码</span>
          </label>
        </div>

        <div v-if="cfg.captcha_provider === 'turnstile'" class="grid grid-cols-1 sm:grid-cols-2 gap-3.5 text-xs pt-2 border-t border-slate-100 dark:border-slate-800">
          <div>
            <label class="block text-slate-500 mb-1">Turnstile Site Key</label>
            <input v-model="cfg.turnstile_site_key" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">Turnstile Secret Key</label>
            <input v-model="cfg.turnstile_secret_key" type="password" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>
      </div>

      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 class="font-bold text-sm">SMTP 邮箱验证码注册 & 邮箱后缀白名单</h3>
            <p class="text-xs text-slate-500 mt-0.5">开启后注册必须通过 6 位邮件验证码校验真实邮箱（发信前自动强制校验上方图形验证码，防发信接口被盗刷）。</p>
          </div>
          <div class="flex items-center gap-2 text-xs">
            <input v-model="smtpTestRecipient" placeholder="测试收件邮箱（留空发给自己）" class="px-3 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 w-48" />
            <button type="button" :disabled="testingSMTP" @click="testSMTP" class="px-3.5 py-1.5 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20 font-medium inline-flex items-center gap-1">
              <Play class="w-3.5 h-3.5" /> {{ testingSMTP ? '发送中...' : '发送测试邮件' }}
            </button>
          </div>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-4 text-xs items-center">
          <label class="inline-flex items-center gap-2 cursor-pointer">
            <input type="checkbox" v-model="cfg.email_verify_required" class="accent-indigo-600" />
            <span>开启「注册必须验证 6 位邮箱验证码」</span>
          </label>
          <div>
            <label class="block text-slate-500 mb-1">允许注册的邮箱后缀白名单（留空不限，防一次性临时邮箱）</label>
            <input v-model="cfg.email_allowed_domains" placeholder="例如：gmail.com, qq.com, 163.com, outlook.com" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-3 gap-3.5 text-xs pt-2 border-t border-slate-100 dark:border-slate-800">
          <div>
            <label class="block text-slate-500 mb-1">SMTP 服务器地址</label>
            <input v-model="cfg.smtp_host" placeholder="smtp.gmail.com / smtp.qq.com" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">SMTP 端口</label>
            <input v-model.number="cfg.smtp_port" type="number" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">加密方式</label>
            <select v-model="cfg.smtp_tls_mode" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option value="ssl">SSL / TLS 直连 (通常 465 端口)</option>
              <option value="starttls">STARTTLS (通常 587 / 25 端口)</option>
            </select>
          </div>
          <div>
            <label class="block text-slate-500 mb-1">SMTP 登录账号</label>
            <input v-model="cfg.smtp_user" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">SMTP 密码 / 授权码</label>
            <input v-model="cfg.smtp_pass" type="password" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">发件人显示邮箱（留空同账号）</label>
            <input v-model="cfg.smtp_from" placeholder="noreply@example.com" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>
      </div>

      <button type="submit" class="px-6 py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-semibold shadow-md shadow-indigo-600/20">
        保存验证码与发信配置
      </button>
    </form>

    <!-- 4. Telegram Bot Configuration -->
    <form v-else-if="subTab === 'telegram'" @submit.prevent="saveSettings()" class="space-y-5 max-w-2xl">
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="font-bold text-sm">Telegram 机器人内置长轮询服务</h3>
          <span v-if="tgStatus.running" class="px-2.5 py-1 rounded-full bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 text-xs font-medium">
            🟢 运行中 {{ tgStatus.bot_username ? `(@${tgStatus.bot_username})` : '' }}
          </span>
          <span v-else class="px-2.5 py-1 rounded-full bg-slate-100 dark:bg-slate-800 text-slate-500 text-xs">
            ⚪ 未运行
          </span>
        </div>

        <p class="text-xs text-slate-500 leading-relaxed">
          1. 在 Telegram 找 <code class="font-mono">@BotFather</code> 发送 <code class="font-mono">/newbot</code> 创建一个机器人并获取 Token；<br />
          2. 填入下方并开启开关保存，无需配置任何 Webhook 回调域名，服务会自动建立长连接；<br />
          3. 请确保在「代理与域名」中填写了正确的<b>站点基址</b>，以便机器人返回完整的论坛外链；<br />
          4. 开启后去顶部导航<b>「API 与分享」</b>生成一次性 <code class="font-mono">/bind</code> 口令发给机器人即可绑定使用。
        </p>

        <div v-if="tgStatus.last_error" class="p-3 rounded-xl bg-rose-50 dark:bg-rose-950/30 border border-rose-200 dark:border-rose-800/50 text-xs text-rose-600 dark:text-rose-300">
          状态提示：{{ tgStatus.last_error }}
        </div>

        <div class="space-y-3 text-xs pt-1">
          <label class="inline-flex items-center gap-2 cursor-pointer font-medium">
            <input type="checkbox" v-model="cfg.tg_bot_enabled" class="accent-indigo-600" />
            <span>启用 Telegram 机器人服务</span>
          </label>
          <div>
            <label class="block text-slate-500 mb-1">Telegram Bot Token</label>
            <input v-model="cfg.tg_bot_token" type="password" placeholder="1234567890:AAH..." class="w-full px-3.5 py-2.5 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>

        <button type="submit" class="px-6 py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-semibold shadow-md shadow-indigo-600/20">
          保存并热应用机器人配置
        </button>
      </div>
    </form>

    <!-- 5. Storage Strategies -->
    <div v-else-if="subTab === 'strategies'" class="space-y-4">
      <div class="flex items-center justify-between">
        <p class="text-xs text-slate-500">支持本地磁盘、Cloudflare R2 / AWS S3 / MinIO / OSS、SFTP 远程主机以及 WebDAV。</p>
        <button @click="openNewStrategy" class="px-3.5 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium inline-flex items-center gap-1">
          <Plus class="w-3.5 h-3.5" /> 新增存储策略
        </button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div v-for="st in strategies" :key="st.id" class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-5 flex items-start justify-between gap-3">
          <div class="space-y-1.5">
            <div class="flex items-center gap-2">
              <span class="font-bold text-sm">{{ st.name }}</span>
              <span class="px-2 py-0.5 rounded-md bg-slate-100 dark:bg-slate-800 text-[11px] font-mono uppercase">{{ st.driver }}</span>
              <span v-if="st.is_default" class="px-2 py-0.5 rounded-md bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 text-[11px] font-medium">默认</span>
              <span v-if="st.admin_only" class="px-2 py-0.5 rounded-md bg-amber-500/15 text-amber-600 text-[11px]">仅管理员</span>
            </div>
            <p class="text-xs text-slate-500">
              外链输出：{{ st.url_mode === 'direct' && st.custom_domain ? `外部域名直出 (${st.custom_domain})` : '图床代理输出（访问时重新验证）' }}
            </p>
          </div>
          <div class="flex items-center gap-1.5">
            <button @click="openEditStrategy(st)" class="p-2 rounded-xl hover:bg-slate-100 dark:hover:bg-slate-800 text-slate-600 dark:text-slate-300" title="编辑">
              <Edit3 class="w-4 h-4" />
            </button>
            <button v-if="!st.is_default" @click="deleteStrategy(st)" class="p-2 rounded-xl hover:bg-rose-50 dark:hover:bg-rose-950/40 text-rose-500" title="删除">
              <Trash2 class="w-4 h-4" />
            </button>
          </div>
        </div>
      </div>

      <!-- Strategy Modal -->
      <div v-if="showStModal" @click.self="showStModal = false" class="fixed inset-0 z-50 bg-black/65 flex items-center justify-center p-4">
        <div class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl max-w-lg w-full max-h-[90vh] overflow-y-auto p-6 space-y-4 text-xs">
          <h3 class="font-bold text-base">{{ stForm.id ? '编辑存储策略' : '新增存储策略' }}</h3>

          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block text-slate-500 mb-1">策略名称</label>
              <input v-model="stForm.name" placeholder="例如：Cloudflare R2 / 远程存储主机" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
            <div>
              <label class="block text-slate-500 mb-1">存储驱动类型</label>
              <select v-model="stForm.driver" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
                <option value="local">本地磁盘 (Local)</option>
                <option value="s3">S3 兼容存储 (R2 / S3 / MinIO / OSS)</option>
                <option value="sftp">SFTP 远程服务器</option>
                <option value="webdav">WebDAV (NAS / OpenList)</option>
              </select>
            </div>
          </div>

          <div v-if="stForm.driver === 'local'">
            <label class="block text-slate-500 mb-1">容器内存储目录路径</label>
            <input v-model="stForm.config.local_root" placeholder="/data/uploads" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>

          <div v-else-if="stForm.driver === 's3'" class="space-y-3">
            <div class="grid grid-cols-2 gap-3">
              <div class="col-span-2">
                <label class="block text-slate-500 mb-1">Endpoint 地址（如 https://&lt;accountid&gt;.r2.cloudflarestorage.com）</label>
                <input v-model="stForm.config.endpoint" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">Bucket 桶名称</label>
                <input v-model="stForm.config.bucket" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">Region 区域（R2 填 auto）</label>
                <input v-model="stForm.config.region" placeholder="auto" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">Access Key ID</label>
                <input v-model="stForm.config.access_key" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">Secret Access Key</label>
                <input v-model="stForm.config.secret_key" type="password" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
            </div>
            <div class="flex items-center justify-between gap-3">
              <input v-model="stForm.config.base_prefix" placeholder="可选桶内子目录前缀（如 img）" class="flex-1 px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              <label class="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" v-model="stForm.config.force_path_style" class="accent-indigo-600" />
                <span>Path-Style 模式</span>
              </label>
            </div>
          </div>

          <div v-else-if="stForm.driver === 'sftp'" class="space-y-3">
            <div class="grid grid-cols-3 gap-3">
              <div class="col-span-2">
                <label class="block text-slate-500 mb-1">远程服务器 IP / 域名</label>
                <input v-model="stForm.config.sftp_host" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">SSH 端口</label>
                <input v-model.number="stForm.config.sftp_port" type="number" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
            </div>
            <div class="grid grid-cols-2 gap-3">
              <div>
                <label class="block text-slate-500 mb-1">SSH 用户名</label>
                <input v-model="stForm.config.sftp_user" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">认证方式</label>
                <select v-model="stForm.config.sftp_auth_type" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
                  <option value="password">密码认证</option>
                  <option value="key">SSH 私钥认证</option>
                </select>
              </div>
            </div>
            <div v-if="stForm.config.sftp_auth_type === 'key'" class="space-y-2">
              <label class="block text-slate-500">PEM / OpenSSH 私钥内容</label>
              <textarea v-model="stForm.config.sftp_private_key" rows="3" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800"></textarea>
            </div>
            <div v-else>
              <label class="block text-slate-500 mb-1">SSH 密码</label>
              <input v-model="stForm.config.sftp_password" type="password" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
            <div>
              <label class="block text-slate-500 mb-1">远程存储根目录</label>
              <input v-model="stForm.config.sftp_root" placeholder="/var/uploads" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
          </div>

          <div v-else-if="stForm.driver === 'webdav'" class="space-y-3">
            <div>
              <label class="block text-slate-500 mb-1">WebDAV 服务地址（如 https://nas.example.com/dav）</label>
              <input v-model="stForm.config.webdav_url" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
            <div class="grid grid-cols-2 gap-3">
              <div>
                <label class="block text-slate-500 mb-1">账号</label>
                <input v-model="stForm.config.webdav_user" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
              <div>
                <label class="block text-slate-500 mb-1">密码</label>
                <input v-model="stForm.config.webdav_password" type="password" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
              </div>
            </div>
            <div>
              <label class="block text-slate-500 mb-1">子目录路径（选填）</label>
              <input v-model="stForm.config.webdav_root" placeholder="imgbed" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
          </div>

          <div class="pt-3 border-t border-slate-100 dark:border-slate-800 space-y-3">
            <div>
              <label class="block text-slate-500 mb-1">外链 URL 输出方式</label>
              <select v-model="stForm.url_mode" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
                <option value="proxy">图床代理输出（推荐：按当前权限重新验证）</option>
                <option value="direct">拼接自定义外部直链域名（适合已绑定公开域名的 R2 / OSS）</option>
              </select>
            </div>
            <div v-if="stForm.url_mode === 'direct'">
              <p role="alert" class="mb-2 text-amber-700 dark:text-amber-300">外部直链绕过图床权限。转私有或删除后，旧链接可能仍可访问；请同时收回存储端权限并清理缓存。</p>
              <label class="block text-slate-500 mb-1">外部自定义访问域名</label>
              <input v-model="stForm.custom_domain" placeholder="https://cdn.example.com" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            </div>
            <div class="flex items-center gap-5">
              <label class="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" v-model="stForm.is_default" class="accent-indigo-600" />
                <span>设为全站默认存储策略</span>
              </label>
              <label class="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" v-model="stForm.admin_only" class="accent-indigo-600" />
                <span>仅管理员可用</span>
              </label>
            </div>
          </div>

          <div class="flex items-center justify-between pt-2">
            <button type="button" :disabled="testingSt" @click="testStrategy" class="px-3.5 py-2 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20 font-medium inline-flex items-center gap-1">
              <Play class="w-3.5 h-3.5" /> {{ testingSt ? '测试读写中...' : '测试读写连通性' }}
            </button>
            <div class="flex items-center gap-2">
              <button type="button" @click="showStModal = false" class="px-4 py-2 rounded-xl text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800">取消</button>
              <button type="button" @click="saveStrategy" class="px-4 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white font-medium">保存策略</button>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- 6. Users & Invites -->
    <div v-else-if="subTab === 'users'" class="space-y-6">
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <h3 class="font-bold text-sm">手动创建子账号 & 用户管理</h3>
        <form @submit.prevent="createUser" class="grid grid-cols-2 sm:grid-cols-7 gap-2.5 text-xs items-center">
          <input v-model="newUser.username" required placeholder="用户名" class="px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          <input v-model="newUser.email" type="email" required placeholder="邮箱" class="px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          <input v-model="newUser.password" type="password" required placeholder="初始密码 (>=6位)" class="px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          <input v-model.number="newUser.quota_mb" type="number" min="0" placeholder="配额MB (0不限)" class="px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          <select v-model="newUser.role" class="px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
            <option value="user">普通用户</option>
            <option value="admin">管理员</option>
          </select>
          <label class="inline-flex items-center gap-1.5 cursor-pointer px-1">
            <input type="checkbox" v-model="newUser.allow_original" class="accent-indigo-600" />
            <span>允许原图</span>
          </label>
          <button type="submit" class="px-3 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white font-medium">创建账号</button>
        </form>

        <div class="overflow-x-auto pt-2">
          <table class="w-full text-xs text-left">
            <thead class="text-slate-400 border-b border-slate-100 dark:border-slate-800">
              <tr>
                <th class="py-2">用户</th>
                <th class="py-2">角色 / 权限 / TG</th>
                <th class="py-2">图片数</th>
                <th class="py-2">已用 / 配额</th>
                <th class="py-2 text-right">操作</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
              <tr v-for="u in users" :key="u.id">
                <td class="py-2.5">
                  <div class="font-semibold">{{ u.username }}</div>
                  <div class="text-[11px] text-slate-400">{{ u.email }}</div>
                </td>
                <td class="py-2.5 space-x-1">
                  <span :class="u.role === 'admin' ? 'bg-indigo-500/15 text-indigo-600 dark:text-indigo-400' : 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300'" class="px-2 py-0.5 rounded-md font-medium">
                    {{ u.role === 'admin' ? '管理员' : '子账号' }}
                  </span>
                  <span v-if="u.allow_original || u.role === 'admin'" class="px-2 py-0.5 rounded-md bg-emerald-500/15 text-emerald-600 dark:text-emerald-400">可传原图</span>
                  <span v-if="u.tg_chat_id" class="px-2 py-0.5 rounded-md bg-sky-500/15 text-sky-600 dark:text-sky-400">TG已绑</span>
                  <span v-if="u.status !== 'active'" class="px-2 py-0.5 rounded-md bg-rose-500/15 text-rose-500">已停用</span>
                </td>
                <td class="py-2.5">{{ u.image_count }} 张</td>
                <td class="py-2.5">{{ formatBytes(u.used_bytes) }} / {{ u.quota_bytes > 0 ? formatBytes(u.quota_bytes) : '无限制' }}</td>
                <td class="py-2.5 text-right space-x-3">
                  <button @click="openEditUser(u)" class="text-indigo-600 dark:text-indigo-400 hover:underline">编辑/改密</button>
                  <button @click="removeUser(u)" class="text-rose-500 hover:underline">删除</button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <h3 class="font-bold text-sm">邀请码生成与管理</h3>
          <form @submit.prevent="createInvite" class="flex flex-wrap items-center gap-2 text-xs">
            <span>初始配额(MB):</span>
            <input v-model.number="invForm.quota_mb" type="number" class="w-24 px-2.5 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            <span>可用次数:</span>
            <input v-model.number="invForm.max_uses" type="number" min="1" class="w-16 px-2.5 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
            <select v-model.number="invForm.expire_days" class="px-2.5 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option :value="7">7天有效</option>
              <option :value="30">30天有效</option>
              <option :value="0">永不过期</option>
            </select>
            <button type="submit" class="px-3.5 py-1.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white font-medium">生成邀请码</button>
          </form>
        </div>

        <div v-if="!invites.length" class="text-xs text-slate-400 text-center py-3">暂无邀请码</div>
        <div v-else class="overflow-x-auto">
          <table class="w-full text-xs text-left">
            <thead class="text-slate-400 border-b border-slate-100 dark:border-slate-800">
              <tr>
                <th class="py-2">邀请码</th>
                <th class="py-2">赠送配额</th>
                <th class="py-2">已用 / 上限</th>
                <th class="py-2">过期时间</th>
                <th class="py-2 text-right">操作</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
              <tr v-for="ic in invites" :key="ic.id">
                <td class="py-2 font-mono font-semibold">{{ ic.code }}</td>
                <td class="py-2">{{ formatBytes(ic.quota_bytes) }}</td>
                <td class="py-2">{{ ic.used_count }} / {{ ic.max_uses }}</td>
                <td class="py-2 text-slate-500">{{ ic.expires_at ? formatTime(ic.expires_at) : '永久' }}</td>
                <td class="py-2 text-right space-x-3">
                  <button @click="copyText(ic.code, '邀请码已复制')" class="text-indigo-600 hover:underline inline-flex items-center gap-0.5"><Copy class="w-3 h-3" /> 复制</button>
                  <button @click="removeInvite(ic.id)" class="text-rose-500 hover:underline">删除</button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <div v-if="editUserModal" @click.self="editUserModal = false" class="fixed inset-0 z-50 bg-black/60 flex items-center justify-center p-4">
        <div class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl max-w-sm w-full p-6 space-y-3.5 text-xs">
          <h3 class="font-bold text-base">编辑用户：{{ editUserForm.username }}</h3>
          <div>
            <label class="block text-slate-500 mb-1">容量配额 (MB，0 表示不限空间)</label>
            <input v-model.number="editUserForm.quota_mb" type="number" min="0" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div>
              <label class="block text-slate-500 mb-1">角色</label>
              <select v-model="editUserForm.role" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
                <option value="user">普通用户</option>
                <option value="admin">管理员</option>
              </select>
            </div>
            <div>
              <label class="block text-slate-500 mb-1">状态</label>
              <select v-model="editUserForm.status" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
                <option value="active">正常启用</option>
                <option value="disabled">封禁停用</option>
              </select>
            </div>
          </div>
          <label v-if="editUserForm.role !== 'admin'" class="inline-flex items-center gap-2 cursor-pointer pt-1">
            <input type="checkbox" v-model="editUserForm.allow_original" class="accent-indigo-600" />
            <span>允许该用户取消压缩上传无损原图</span>
          </label>
          <div>
            <label class="block text-slate-500 mb-1">重置密码（留空则不修改密码）</label>
            <input v-model="editUserForm.new_password" type="password" placeholder="留空不修改" class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div class="flex justify-end gap-2 pt-2">
            <button @click="editUserModal = false" class="px-4 py-2 rounded-xl text-slate-500">取消</button>
            <button @click="saveEditUser" class="px-4 py-2 rounded-xl bg-indigo-600 text-white font-medium">保存</button>
          </div>
        </div>
      </div>
    </div>

    <!-- 7. Database Live Migration & Snapshot Backup -->
    <div v-else-if="subTab === 'database'" class="space-y-5">
      <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 flex flex-col sm:flex-row sm:items-center justify-between gap-4">
        <div class="space-y-1">
          <div class="text-sm font-bold flex items-center gap-2">
            <span>当前运行数据库引擎：</span>
            <span class="px-2.5 py-0.5 rounded-lg bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 font-mono uppercase text-xs">
              {{ dbInfo.driver }}
            </span>
          </div>
          <p class="text-xs text-slate-500">
            <template v-if="dbInfo.driver === 'sqlite'">SQLite 文件位置：<code class="font-mono">{{ dbInfo.sqlite_path }}</code>（WAL 高性能模式）</template>
            <template v-else>MySQL 实例：<code class="font-mono">{{ dbInfo.mysql_user }}@{{ dbInfo.mysql_host }}:{{ dbInfo.mysql_port }}/{{ dbInfo.mysql_db }}</code></template>
          </p>
        </div>

        <a href="/api/app/admin/backup" class="px-4 py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium inline-flex items-center gap-1.5 shrink-0 shadow-sm">
          <Download class="w-4 h-4" /> 一键下载数据库与配置快照备份 (.zip)
        </a>
      </div>

      <div v-if="dbInfo.driver === 'sqlite'" class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4 max-w-2xl">
        <div>
          <h3 class="font-bold text-sm flex items-center gap-2">
            <RefreshCw class="w-4 h-4 text-indigo-500" />
            <span>从 SQLite 一键无损在线热迁移至 MySQL</span>
          </h3>
          <p class="text-xs text-slate-500 mt-1">
            无需停机、历史论坛外链 100% 保持原样：系统会自动在目标空 MySQL 数据库建表、在单个事务中完整复制全部 8 张表数据并保留原主键 ID，校验无误后立即热切换连接。
          </p>
        </div>

        <form @submit.prevent="runMySQLMigration" class="grid grid-cols-1 sm:grid-cols-2 gap-3.5 text-xs">
          <div>
            <label class="block text-slate-500 mb-1">MySQL 主机地址</label>
            <input v-model="mysqlForm.host" required class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">端口</label>
            <input v-model.number="mysqlForm.port" type="number" required class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">目标空数据库名 (需预先建好空库)</label>
            <input v-model="mysqlForm.database" required class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">MySQL 用户名</label>
            <input v-model="mysqlForm.user" required class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div class="sm:col-span-2">
            <label class="block text-slate-500 mb-1">MySQL 密码</label>
            <input v-model="mysqlForm.password" type="password" class="w-full px-3 py-2 font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div class="sm:col-span-2 pt-1">
            <button :disabled="migrating" type="submit" class="px-5 py-2.5 rounded-xl bg-emerald-600 hover:bg-emerald-500 disabled:opacity-50 text-white font-semibold">
              {{ migrating ? '正在校验并迁移全表数据...' : '测试连接并一键热迁移至 MySQL' }}
            </button>
          </div>
        </form>
      </div>

      <div v-else class="p-4 rounded-2xl bg-emerald-50 dark:bg-emerald-950/30 border border-emerald-200 dark:border-emerald-800/60 text-xs text-emerald-700 dark:text-emerald-300 flex items-center gap-2">
        <CheckCircle2 class="w-4 h-4 shrink-0" />
        <span>当前系统已稳定运行在 MySQL 数据库引擎上。</span>
      </div>
    </div>
  </div>
</template>
