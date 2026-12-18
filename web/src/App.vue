<script setup>
import { computed, onMounted, ref } from 'vue'
import {
  UploadCloud, Images, KeyRound, Settings, LogOut, Sun, Moon, Monitor,
  Image as ImageIcon, LogIn
} from 'lucide-vue-next'
import { apiFetch, formatBytes, notify, toastState } from './api'
import { publicOrigin } from './origins'
import SetupWizard from './components/SetupWizard.vue'
import AuthView from './components/AuthView.vue'
import ShareView from './components/ShareView.vue'
import UploadView from './components/UploadView.vue'
import GalleryView from './components/GalleryView.vue'
import TokensSharesView from './components/TokensSharesView.vue'
import AdminView from './components/AdminView.vue'

const bootLoading = ref(true)
const initialized = ref(true)
const siteName = ref('Img-Lite 图床')
const siteBaseURL = ref('')
const allowGuestUpload = ref(false)
const allowRegister = ref(false)
const requireInvite = ref(true)
const maxUploadSizeMb = ref(100)
const convertToWebp = ref(true)
const watermarkEnabled = ref(false)
const canUploadOriginal = ref(false)
const captchaProvider = ref('builtin')
const captchaOnRegister = ref(true)
const captchaOnGuestUpload = ref(false)
const turnstileSiteKey = ref('')
const emailVerifyRequired = ref(false)
const tgBotEnabled = ref(false)
const tgBotUsername = ref('')
const user = ref(null)
const strategies = ref([])
const stats = ref(null)

const currentTab = ref('upload') // 'upload' | 'gallery' | 'tokens' | 'admin' | 'login'
const themeMode = ref(localStorage.getItem('imglite_theme') || 'system')

const shareCode = computed(() => {
  const m = window.location.pathname.match(/^\/s\/([a-zA-Z0-9_-]+)/)
  return m ? m[1] : ''
})

function applyTheme(mode) {
  themeMode.value = mode
  localStorage.setItem('imglite_theme', mode)
  const prefersDark = window.matchMedia('(prefers-color-scheme: dark)').matches
  const isDark = mode === 'dark' || (mode === 'system' && prefersDark)
  document.documentElement.classList.toggle('dark', isDark)
}

function cycleTheme() {
  const order = ['system', 'light', 'dark']
  const next = order[(order.indexOf(themeMode.value) + 1) % order.length]
  applyTheme(next)
}

async function loadBootstrap() {
  bootLoading.value = true
  try {
    const res = await apiFetch('/api/app/bootstrap')
    initialized.value = res.initialized
    siteName.value = res.site_name || 'Img-Lite 图床'
    document.title = siteName.value
    // Only older servers omit the field. An explicit empty base means relative links.
    siteBaseURL.value = res.site_base_url === undefined ? window.location.origin : publicOrigin(res.site_base_url) || ''
    allowGuestUpload.value = res.allow_guest_upload
    allowRegister.value = res.allow_register
    requireInvite.value = res.require_invite
    maxUploadSizeMb.value = res.max_upload_size_mb
    convertToWebp.value = res.convert_to_webp
    watermarkEnabled.value = res.watermark_enabled
    canUploadOriginal.value = !!res.can_upload_original
    captchaProvider.value = res.captcha_provider || 'builtin'
    captchaOnRegister.value = !!res.captcha_on_register
    captchaOnGuestUpload.value = !!res.captcha_on_guest_upload
    turnstileSiteKey.value = res.turnstile_site_key || ''
    emailVerifyRequired.value = !!res.email_verify_required
    tgBotEnabled.value = !!res.tg_bot_enabled
    tgBotUsername.value = res.tg_bot_username || ''
    user.value = res.user
    strategies.value = res.strategies || []
    if (res.user) {
      refreshStats()
      if (currentTab.value === 'login') currentTab.value = 'upload'
    }
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    bootLoading.value = false
  }
}

async function refreshStats() {
  if (!user.value) return
  try {
    stats.value = await apiFetch('/api/app/stats')
  } catch (_) {}
}

async function logout() {
  await apiFetch('/api/app/logout', { method: 'POST' })
  user.value = null
  stats.value = null
  canUploadOriginal.value = false
  currentTab.value = 'upload'
  notify('已安全退出')
}

onMounted(() => {
  applyTheme(themeMode.value)
  window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
    if (themeMode.value === 'system') applyTheme('system')
  })
  if (!shareCode.value) {
    loadBootstrap()
  } else {
    bootLoading.value = false
  }
})
</script>

<template>
  <!-- Global Toast Stack -->
  <div class="fixed bottom-5 right-5 z-[100] flex flex-col gap-2 max-w-sm pointer-events-none">
    <div v-for="t in toastState.items" :key="t.id"
      :class="t.type === 'error' ? 'bg-rose-600 text-white' : 'bg-slate-900 dark:bg-white text-white dark:text-slate-900'"
      class="px-4 py-2.5 rounded-xl shadow-xl text-xs font-medium pointer-events-auto transition-all">
      {{ t.msg }}
    </div>
  </div>

  <!-- 1. Public / Password Album Share Route (/s/:code) -->
  <ShareView v-if="shareCode" :code="shareCode" />

  <!-- 2. Initial Loading -->
  <div v-else-if="bootLoading" class="min-h-screen flex items-center justify-center text-sm text-slate-400">
    正在加载...
  </div>

  <!-- 3. One-Time Setup Wizard -->
  <SetupWizard v-else-if="!initialized" @completed="loadBootstrap" />

  <!-- 4. Low-Profile Private Login Gate -->
  <AuthView
    v-else-if="(!user && !allowGuestUpload) || currentTab === 'login'"
    :site-name="siteName"
    :allow-register="allowRegister"
    :require-invite="requireInvite"
    :captcha-provider="captchaProvider"
    :captcha-on-register="captchaOnRegister"
    :turnstile-site-key="turnstileSiteKey"
    :email-verify-required="emailVerifyRequired"
    @authenticated="loadBootstrap"
  />

  <!-- 5. Main Workspace Shell -->
  <div v-else class="min-h-screen flex flex-col">
    <!-- Top Header -->
    <header class="sticky top-0 z-30 bg-white/85 dark:bg-slate-900/85 backdrop-blur-md border-b border-slate-200/80 dark:border-slate-800">
      <div class="max-w-6xl mx-auto px-4 h-14 max-sm:mb-10 flex items-center justify-between gap-3">
        <div class="flex items-center gap-5">
          <div @click="currentTab = 'upload'" class="flex items-center gap-2.5 cursor-pointer">
            <div class="w-8 h-8 rounded-xl bg-gradient-to-tr from-indigo-600 to-cyan-500 flex items-center justify-center text-white shadow-xs">
              <ImageIcon class="w-4 h-4" />
            </div>
            <span class="font-bold text-sm tracking-tight max-sm:truncate max-sm:max-w-36">{{ siteName }}</span>
          </div>

          <nav class="flex items-center gap-1 max-sm:absolute max-sm:inset-x-2 max-sm:bottom-2 max-sm:justify-evenly max-sm:[&>button]:px-1 max-sm:[&_svg]:hidden">
            <button @click="currentTab = 'upload'"
              :class="currentTab === 'upload' ? 'bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 font-semibold' : 'text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800'"
              class="px-3 py-1.5 rounded-xl text-xs inline-flex items-center gap-1.5 transition">
              <UploadCloud class="w-3.5 h-3.5" /> 上传台
            </button>

            <button v-if="user" @click="currentTab = 'gallery'"
              :class="currentTab === 'gallery' ? 'bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 font-semibold' : 'text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800'"
              class="px-3 py-1.5 rounded-xl text-xs inline-flex items-center gap-1.5 transition">
              <Images class="w-3.5 h-3.5" /> 我的图库
            </button>

            <button v-if="user" @click="currentTab = 'tokens'"
              :class="currentTab === 'tokens' ? 'bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 font-semibold' : 'text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800'"
              class="px-3 py-1.5 rounded-xl text-xs inline-flex items-center gap-1.5 transition">
              <KeyRound class="w-3.5 h-3.5" /> API 与分享
            </button>

            <button v-if="user?.role === 'admin'" @click="currentTab = 'admin'"
              :class="currentTab === 'admin' ? 'bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 font-semibold' : 'text-slate-600 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800'"
              class="px-3 py-1.5 rounded-xl text-xs inline-flex items-center gap-1.5 transition">
              <Settings class="w-3.5 h-3.5" /> 系统管理
            </button>
          </nav>
        </div>

        <div class="flex items-center gap-2.5">
          <div v-if="user && stats" class="hidden md:flex items-center gap-2 px-3 py-1 rounded-xl bg-slate-100 dark:bg-slate-800 text-[11px] text-slate-600 dark:text-slate-300">
            <span>{{ stats.user_images }} 张</span>
            <span>·</span>
            <span>{{ formatBytes(stats.user_size_bytes) }}<template v-if="stats.user_quota_bytes > 0"> / {{ formatBytes(stats.user_quota_bytes) }}</template></span>
            <span v-if="stats.user_saved_bytes > 0" class="text-emerald-600 dark:text-emerald-400 font-medium">
              (WebP 已省 {{ formatBytes(stats.user_saved_bytes) }})
            </span>
          </div>

          <button @click="cycleTheme" class="p-2 rounded-xl hover:bg-slate-100 dark:hover:bg-slate-800 text-slate-500" :title="`主题: ${themeMode}`">
            <Sun v-if="themeMode === 'light'" class="w-4 h-4" />
            <Moon v-else-if="themeMode === 'dark'" class="w-4 h-4" />
            <Monitor v-else class="w-4 h-4" />
          </button>

          <button v-if="user" @click="logout" class="px-2.5 py-1.5 rounded-xl hover:bg-rose-50 dark:hover:bg-rose-950/40 text-xs text-slate-600 dark:text-slate-300 hover:text-rose-600 inline-flex items-center gap-1 transition" title="退出登录">
            <LogOut class="w-3.5 h-3.5" />
            <span class="hidden sm:inline">{{ user.username }}</span>
          </button>
          <button v-else @click="currentTab = 'login'" class="px-3 py-1.5 rounded-xl bg-indigo-600 text-white text-xs font-medium inline-flex items-center gap-1">
            <LogIn class="w-3.5 h-3.5" /> 登录
          </button>
        </div>
      </div>
    </header>

    <main class="flex-1 max-w-6xl w-full mx-auto px-4 py-6">
      <UploadView
        v-if="currentTab === 'upload'"
        :user="user"
        :strategies="strategies"
        :default-webp="convertToWebp"
        :default-watermark="watermarkEnabled"
        :can-upload-original="canUploadOriginal"
        :max-size-mb="maxUploadSizeMb"
        :captcha-provider="captchaProvider"
        :captcha-on-guest-upload="captchaOnGuestUpload"
        :turnstile-site-key="turnstileSiteKey"
        @uploaded="refreshStats"
      />
      <GalleryView
        v-else-if="currentTab === 'gallery' && user"
        :user="user"
        :site-base-url="siteBaseURL"
        @changed="refreshStats"
      />
      <TokensSharesView
        v-else-if="currentTab === 'tokens' && user"
        :user="user"
        :can-upload-original="canUploadOriginal"
        :site-base-url="siteBaseURL"
        :tg-bot-enabled="tgBotEnabled"
        :tg-bot-username="tgBotUsername"
        @user-updated="loadBootstrap"
      />
      <AdminView
        v-else-if="currentTab === 'admin' && user?.role === 'admin'"
        @settings-updated="loadBootstrap"
      />
    </main>
  </div>
</template>
