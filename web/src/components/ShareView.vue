<script setup>
import { onMounted, ref } from 'vue'
import { Lock, Copy, FolderOpen } from 'lucide-vue-next'
import { apiFetch, copyText, getLinkByFormat, notify } from '../api'
import LightboxModal from './LightboxModal.vue'

const props = defineProps({
  code: String
})

const loading = ref(true)
const errorMsg = ref('')
const locked = ref(false)
const albumName = ref('')
const description = ref('')
const items = ref([])
const password = ref('')
const activeImage = ref(null)
const copyFmt = ref('markdown')

async function loadShare() {
  loading.value = true
  errorMsg.value = ''
  try {
    const res = await apiFetch(`/api/public/shares/${props.code}`)
    locked.value = res.locked
    albumName.value = res.album_name
    description.value = res.description || ''
    items.value = res.items || []
  } catch (e) {
    errorMsg.value = e.message
  } finally {
    loading.value = false
  }
}

async function unlock() {
  try {
    await apiFetch(`/api/public/shares/${props.code}/unlock`, {
      method: 'POST',
      body: { password: password.value }
    })
    notify('密码验证通过')
    await loadShare()
  } catch (e) {
    notify(e.message, 'error')
  }
}

function copyAll() {
  const txt = items.value.map(i => getLinkByFormat(i, copyFmt.value)).join('\n')
  copyText(txt, `已批量复制全部 ${items.value.length} 张链接`)
}

onMounted(loadShare)
</script>

<template>
  <div class="min-h-screen bg-slate-50 dark:bg-slate-950 p-4 sm:p-8">
    <div v-if="loading" class="text-center py-24 text-sm text-slate-500">正在加载分享相册...</div>

    <div v-else-if="errorMsg" class="max-w-md mx-auto mt-24 bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl p-8 text-center">
      <p class="text-base font-semibold text-rose-500 mb-2">{{ errorMsg }}</p>
      <a href="/" class="text-xs text-indigo-500 hover:underline">返回首页</a>
    </div>

    <div v-else-if="locked" class="max-w-sm mx-auto mt-20 bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl p-7 shadow-lg">
      <div class="flex flex-col items-center text-center mb-5">
        <div class="w-12 h-12 rounded-2xl bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 flex items-center justify-center mb-3">
          <Lock class="w-6 h-6" />
        </div>
        <h2 class="text-lg font-bold">{{ albumName }}</h2>
        <p class="text-xs text-slate-500 mt-1">该相册受访问密码保护</p>
      </div>
      <form @submit.prevent="unlock" class="space-y-3">
        <input v-model="password" type="password" required placeholder="输入访问密码" class="w-full px-3.5 py-2.5 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
        <button type="submit" class="w-full py-2.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-sm font-medium transition">解锁查看</button>
      </form>
    </div>

    <div v-else class="max-w-6xl mx-auto space-y-6">
      <div class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl p-6 flex flex-col sm:flex-row sm:items-center justify-between gap-4">
        <div class="flex items-center gap-3">
          <div class="w-11 h-11 rounded-xl bg-indigo-600/10 text-indigo-600 dark:text-indigo-400 flex items-center justify-center">
            <FolderOpen class="w-5 h-5" />
          </div>
          <div>
            <h1 class="text-xl font-bold">{{ albumName }}</h1>
            <p class="text-xs text-slate-500 dark:text-slate-400 mt-0.5">
              共 {{ items.length }} 张图片 {{ description ? '· ' + description : '' }}
            </p>
          </div>
        </div>
        <div v-if="items.length" class="flex items-center gap-2">
          <select v-model="copyFmt" class="px-3 py-2 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
            <option value="markdown">Markdown</option>
            <option value="bbcode">论坛 BBCode</option>
            <option value="url">图片直链</option>
          </select>
          <button @click="copyAll" class="px-3.5 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium inline-flex items-center gap-1.5">
            <Copy class="w-3.5 h-3.5" /> 复制全部链接
          </button>
        </div>
      </div>

      <div v-if="!items.length" class="text-center py-20 text-sm text-slate-400">该相册暂无图片</div>

      <div v-else class="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 gap-4">
        <div v-for="img in items" :key="img.key" @click="activeImage = img" class="group bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-xl overflow-hidden cursor-pointer hover:shadow-md transition">
          <div class="aspect-square bg-slate-100 dark:bg-slate-800 overflow-hidden relative">
            <img :src="img.links?.thumbnail_url" :alt="img.origin_name" loading="lazy" class="w-full h-full object-cover group-hover:scale-105 transition duration-300" />
          </div>
          <div class="p-2.5 flex items-center justify-between gap-2">
            <span class="text-xs truncate text-slate-600 dark:text-slate-300">{{ img.origin_name }}</span>
            <button @click.stop="copyText(getLinkByFormat(img, copyFmt))" class="p-1 rounded hover:bg-slate-100 dark:hover:bg-slate-800 text-indigo-600 dark:text-indigo-400 shrink-0" title="复制链接">
              <Copy class="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      </div>
    </div>

    <LightboxModal :image="activeImage" @close="activeImage = null" />
  </div>
</template>
