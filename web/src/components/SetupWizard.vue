<script setup>
import { reactive, ref } from 'vue'
import { ShieldCheck, Sparkles } from 'lucide-vue-next'
import { apiFetch, notify } from '../api'
import { publicOrigin } from '../origins'

const emit = defineEmits(['completed'])
const loading = ref(false)
const form = reactive({
  site_name: 'Img-Lite 图床',
  site_url: publicOrigin(window.location.origin) || '',
  username: 'admin',
  email: '',
  password: '',
  confirm: ''
})

async function submit() {
  const siteURL = publicOrigin(form.site_url)
  if (!siteURL) return notify('站点基址仅限 HTTP(S) 协议、主机和可选端口', 'error')
  if (form.password.length < 6) {
    return notify('管理员密码至少需要 6 位', 'error')
  }
  if (form.password !== form.confirm) {
    return notify('两次输入的密码不一致', 'error')
  }
  loading.value = true
  try {
    await apiFetch('/api/app/setup', {
      method: 'POST',
      body: {
        site_name: form.site_name,
        site_url: siteURL,
        username: form.username,
        email: form.email,
        password: form.password
      }
    })
    notify('系统初始化完成，欢迎使用！')
    emit('completed')
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="min-h-screen flex items-center justify-center p-4 bg-gradient-to-br from-slate-50 via-indigo-50/40 to-cyan-50/40 dark:from-slate-950 dark:via-slate-900 dark:to-slate-950">
    <div class="w-full max-w-md bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl shadow-xl p-7">
      <div class="flex items-center gap-3 mb-6">
        <div class="w-11 h-11 rounded-xl bg-gradient-to-tr from-indigo-600 to-cyan-500 flex items-center justify-center text-white shadow-md">
          <Sparkles class="w-5 h-5" />
        </div>
        <div>
          <h1 class="text-xl font-bold tracking-tight">初始化 Img-Lite 图床</h1>
          <p class="text-xs text-slate-500 dark:text-slate-400">一次性安装向导 · 完成后该入口将永久锁定关闭</p>
        </div>
      </div>

      <form @submit.prevent="submit" class="space-y-4">
        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">图床名称</label>
          <input v-model="form.site_name" required class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">站点基址（请确认对外地址，不含子路径）</label>
          <input v-model="form.site_url" type="url" required placeholder="https://img.example.com" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">管理员用户名</label>
            <input v-model="form.username" required class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
          </div>
          <div>
            <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">管理员邮箱</label>
            <input v-model="form.email" type="email" required placeholder="admin@example.com" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
          </div>
        </div>

        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">管理员密码（至少 6 位）</label>
          <input v-model="form.password" type="password" required autocomplete="new-password" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <div>
          <label class="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">确认管理员密码</label>
          <input v-model="form.confirm" type="password" required autocomplete="new-password" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        </div>

        <div class="p-3 rounded-xl bg-emerald-50 dark:bg-emerald-950/40 border border-emerald-200/70 dark:border-emerald-800/50 text-xs text-emerald-700 dark:text-emerald-300 flex items-start gap-2">
          <ShieldCheck class="w-4 h-4 shrink-0 mt-0.5" />
          <span>默认已自动关闭游客上传与自由注册，开启自动转 WebP 压缩及 EXIF 隐私剥离。</span>
        </div>

        <button :disabled="loading" type="submit" class="w-full py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 disabled:opacity-50 text-white font-medium text-sm shadow-md shadow-indigo-600/20 transition">
          {{ loading ? '正在初始化...' : '完成初始化并进入后台' }}
        </button>
      </form>
    </div>
  </div>
</template>
