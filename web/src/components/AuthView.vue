<script setup>
import { computed, onUnmounted, reactive, ref } from 'vue'
import { Lock, KeyRound, Image as ImageIcon, Mail } from 'lucide-vue-next'
import { apiFetch, notify } from '../api'
import CaptchaWidget from './CaptchaWidget.vue'

const props = defineProps({
  siteName: String,
  allowRegister: Boolean,
  requireInvite: Boolean,
  captchaProvider: { type: String, default: 'builtin' },
  captchaOnRegister: Boolean,
  turnstileSiteKey: String,
  emailVerifyRequired: Boolean,
  sessionInvalid: Boolean
})
const emit = defineEmits(['authenticated', 'session-cleared'])

const mode = ref('login') // 'login' | 'register'
const loading = ref(false)
const sendingCode = ref(false)
const countdown = ref(0)
let timer = null

const captchaRef = ref(null)
const captchaData = ref({ captcha_id: '', captcha_code: '', turnstile_token: '' })

const loginForm = reactive({ login: '', password: '' })
const regForm = reactive({ username: '', email: '', password: '', invite_code: '', email_code: '' })

const showRegCaptcha = computed(() => {
  if (!props.captchaProvider || props.captchaProvider === 'off') return false
  return props.captchaOnRegister || props.emailVerifyRequired
})

onUnmounted(() => {
  if (timer) clearInterval(timer)
})

async function doLogin() {
  if (loading.value) return
  loading.value = true
  try {
    await apiFetch('/api/app/login', { method: 'POST', body: loginForm })
    notify('登录成功')
    emit('authenticated')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    loading.value = false
  }
}

async function clearInvalidSession() {
  if (!props.sessionInvalid || loading.value) return
  loading.value = true
  try {
    await apiFetch('/api/app/logout', { method: 'POST' })
    emit('session-cleared')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    loading.value = false
  }
}

async function sendEmailCode() {
  if (!regForm.email || !regForm.email.includes('@')) {
    return notify('请先填写有效的注册邮箱', 'error')
  }
  sendingCode.value = true
  try {
    await apiFetch('/api/app/register/send-code', {
      method: 'POST',
      body: {
        email: regForm.email,
        ...captchaData.value
      }
    })
    notify('6 位验证码已发送至您的邮箱，请查收')
    countdown.value = 60
    if (timer) clearInterval(timer)
    timer = setInterval(() => {
      countdown.value--
      if (countdown.value <= 0) clearInterval(timer)
    }, 1000)
  } catch (e) {
    notify(e.message, 'error')
    captchaRef.value?.refresh()
  } finally {
    sendingCode.value = false
  }
}

async function doRegister() {
  if (loading.value) return
  loading.value = true
  try {
    await apiFetch('/api/app/register', {
      method: 'POST',
      body: {
        ...regForm,
        ...captchaData.value
      }
    })
    notify('注册并登录成功')
    emit('authenticated')
  } catch (e) {
    notify(e.message, 'error')
    captchaRef.value?.refresh()
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="min-h-screen flex items-center justify-center p-4 bg-slate-50 dark:bg-slate-950">
    <div class="w-full max-w-sm bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl shadow-lg p-7">
      <div class="flex flex-col items-center text-center mb-6">
        <div class="w-12 h-12 rounded-2xl bg-gradient-to-tr from-indigo-600 to-cyan-500 flex items-center justify-center text-white shadow-md mb-3">
          <ImageIcon class="w-6 h-6" />
        </div>
        <h1 class="text-lg font-bold tracking-tight">{{ siteName || '私有图床' }}</h1>
        <p class="text-xs text-slate-500 dark:text-slate-400 mt-1">私有授权访问 · 请验证身份后继续</p>
      </div>

      <div v-if="sessionInvalid" role="status" class="mb-4 space-y-2 rounded-xl bg-amber-500/10 p-3 text-xs">
        <p>当前会话已失效或上传需要登录。请重新登录，或清除失效会话；之前的上传不会重试。</p>
        <button type="button" :disabled="loading" @click="clearInvalidSession" class="font-medium text-indigo-600 dark:text-indigo-300 disabled:opacity-50">清除失效会话</button>
      </div>

      <form v-if="mode === 'login'" @submit.prevent="doLogin" class="space-y-4">
        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">用户名或邮箱</label>
          <input v-model="loginForm.login" required autocomplete="username" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>
        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">密码</label>
          <input v-model="loginForm.password" type="password" required autocomplete="current-password" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <button :disabled="loading" type="submit" class="w-full py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 disabled:opacity-50 text-white font-medium text-sm flex items-center justify-center gap-2 shadow-md shadow-indigo-600/20 transition">
          <Lock class="w-4 h-4" />
          <span>{{ loading ? '正在登录...' : '登录图床' }}</span>
        </button>

        <div class="pt-2 text-center">
          <button type="button" @click="mode = 'register'" class="text-xs text-slate-500 hover:text-indigo-500 transition inline-flex items-center gap-1">
            <KeyRound class="w-3.5 h-3.5" />
            <span>{{ allowRegister && !requireInvite ? '注册新账号' : '持有邀请码？点击激活注册' }}</span>
          </button>
        </div>
      </form>

      <form v-else @submit.prevent="doRegister" class="space-y-3.5">
        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">用户名</label>
          <input v-model="regForm.username" required class="w-full px-3.5 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>
        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">邮箱</label>
          <input v-model="regForm.email" type="email" required class="w-full px-3.5 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <div v-if="showRegCaptcha">
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">人机验证</label>
          <CaptchaWidget ref="captchaRef" :provider="captchaProvider" :site-key="turnstileSiteKey" @change="v => (captchaData = v)" />
        </div>

        <div v-if="emailVerifyRequired">
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">邮箱 6 位验证码</label>
          <div class="flex items-center gap-2">
            <input v-model="regForm.email_code" required maxlength="6" placeholder="6 位数字" class="flex-1 px-3.5 py-2 text-sm font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
            <button type="button" :disabled="sendingCode || countdown > 0" @click="sendEmailCode" class="px-3 py-2 rounded-xl bg-indigo-50 dark:bg-indigo-950/50 text-indigo-600 dark:text-indigo-300 hover:bg-indigo-100 disabled:opacity-50 text-xs font-medium shrink-0 inline-flex items-center gap-1">
              <Mail class="w-3.5 h-3.5" />
              <span>{{ countdown > 0 ? `${countdown}s` : (sendingCode ? '发送中' : '获取验证码') }}</span>
            </button>
          </div>
        </div>

        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">设置密码（至少 6 位）</label>
          <input v-model="regForm.password" type="password" required class="w-full px-3.5 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <div v-if="requireInvite || !allowRegister">
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">邀请码</label>
          <input v-model="regForm.invite_code" required placeholder="INV-XXXXXXXXXX" class="w-full px-3.5 py-2 text-sm font-mono rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <button :disabled="loading" type="submit" class="w-full py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 disabled:opacity-50 text-white font-medium text-sm transition">
          {{ loading ? '提交中...' : '创建账号' }}
        </button>

        <div class="pt-1 text-center">
          <button type="button" @click="mode = 'login'" class="text-xs text-slate-500 hover:text-indigo-500 transition">
            返回账号登录
          </button>
        </div>
      </form>
    </div>
  </div>
</template>
