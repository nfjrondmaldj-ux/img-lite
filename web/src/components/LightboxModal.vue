<script setup>
import { onMounted, onUnmounted } from 'vue'
import { X, Copy, ExternalLink, Lock, Globe, Ban, User } from 'lucide-vue-next'
import { FORMAT_OPTIONS, apiFetch, getLinkByFormat, copyText, formatBytes, formatTime, notify } from '../api'

const props = defineProps({
  image: Object,
  isAdmin: Boolean
})
const emit = defineEmits(['close', 'blockedIp'])

function onKey(e) {
  if (e.key === 'Escape') emit('close')
}
onMounted(() => window.addEventListener('keydown', onKey))
onUnmounted(() => window.removeEventListener('keydown', onKey))

function savedPct(img) {
  if (!img || !img.origin_size_bytes || img.origin_size_bytes <= img.size_bytes) return 0
  return Math.round(((img.origin_size_bytes - img.size_bytes) / img.origin_size_bytes) * 100)
}

async function blockUploaderIP(ip) {
  if (!ip || ip === 'telegram') return
  if (!confirm(`确定将上传者 IP (${ip}) 加入黑名单并禁止其继续上传吗？`)) return
  try {
    await apiFetch('/api/app/admin/block-ip', { method: 'POST', body: { ip } })
    notify(`已封禁 IP: ${ip}`)
    emit('blockedIp', ip)
  } catch (e) {
    notify(e.message, 'error')
  }
}
</script>

<template>
  <div v-if="image" @click.self="emit('close')" class="fixed inset-0 z-50 bg-black/75 backdrop-blur-sm flex items-center justify-center p-3 sm:p-6">
    <div class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl max-w-5xl w-full max-h-[92vh] overflow-hidden flex flex-col lg:flex-row shadow-2xl">
      <!-- Image preview pane -->
      <div class="flex-1 bg-slate-100 dark:bg-slate-950/90 flex items-center justify-center p-4 min-h-[260px] max-h-[58vh] lg:max-h-[92vh] relative overflow-auto">
        <img :src="image.links?.url" :alt="image.origin_name" class="max-w-full max-h-full object-contain rounded-lg shadow" />
      </div>

      <!-- Details & Forum Copy Links -->
      <div class="w-full lg:w-96 p-5 flex flex-col justify-between overflow-y-auto border-t lg:border-t-0 lg:border-l border-slate-200 dark:border-slate-800 space-y-5">
        <div class="space-y-4">
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0">
              <h3 class="font-semibold text-sm truncate" :title="image.origin_name">{{ image.origin_name }}</h3>
              <p class="text-xs text-slate-500 dark:text-slate-400 mt-0.5">{{ formatTime(image.created_at) }}</p>
            </div>
            <button @click="emit('close')" class="p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-slate-800 text-slate-500">
              <X class="w-4 h-4" />
            </button>
          </div>

          <div class="grid grid-cols-2 gap-2 text-xs">
            <div class="p-2.5 rounded-xl bg-slate-50 dark:bg-slate-800/60">
              <span class="text-slate-400 block">尺寸 / 格式</span>
              <span class="font-medium">{{ image.width }} × {{ image.height }} · {{ image.extension?.toUpperCase() }}</span>
            </div>
            <div class="p-2.5 rounded-xl bg-slate-50 dark:bg-slate-800/60">
              <span class="text-slate-400 block">文件大小</span>
              <span class="font-medium">
                {{ formatBytes(image.size_bytes) }}
                <span v-if="savedPct(image) > 0" class="text-emerald-600 dark:text-emerald-400">(-{{ savedPct(image) }}%)</span>
              </span>
            </div>
            <div class="p-2.5 rounded-xl bg-slate-50 dark:bg-slate-800/60">
              <span class="text-slate-400 block">存储策略</span>
              <span class="font-medium truncate block">{{ image.strategy_name || '默认存储' }}</span>
            </div>
            <div class="p-2.5 rounded-xl bg-slate-50 dark:bg-slate-800/60">
              <span class="text-slate-400 block">外链权限</span>
              <span class="font-medium inline-flex items-center gap-1">
                <Lock v-if="image.visibility === 'private'" class="w-3.5 h-3.5 text-amber-500" />
                <Globe v-else class="w-3.5 h-3.5 text-emerald-500" />
                {{ image.visibility === 'private' ? '仅自己可见' : '公开外链' }}
              </span>
            </div>

            <!-- Admin Uploader & IP Audit Row -->
            <div v-if="isAdmin" class="col-span-2 p-2.5 rounded-xl bg-slate-50 dark:bg-slate-800/60 flex items-center justify-between gap-2">
              <div class="min-w-0">
                <span class="text-slate-400 block">上传者 / 来源 IP</span>
                <span class="font-medium inline-flex items-center gap-1 truncate">
                  <User class="w-3.5 h-3.5 text-indigo-500 shrink-0" />
                  <span>{{ image.user_id ? `@${image.username}` : '游客 (临时用户)' }}</span>
                  <code v-if="image.uploader_ip" class="font-mono text-[11px] text-slate-500">· {{ image.uploader_ip }}</code>
                </span>
              </div>
              <button
                v-if="image.uploader_ip && image.uploader_ip !== 'telegram' && !image.user_id"
                @click="blockUploaderIP(image.uploader_ip)"
                class="px-2 py-1 rounded-lg bg-rose-500/10 hover:bg-rose-500/20 text-rose-600 dark:text-rose-400 text-[11px] font-medium inline-flex items-center gap-1 shrink-0"
                title="将该游客 IP 加入上传黑名单">
                <Ban class="w-3 h-3" /> 封禁IP
              </button>
            </div>
          </div>

          <div class="space-y-2.5">
            <div v-for="f in FORMAT_OPTIONS" :key="f.key" class="space-y-1">
              <div class="flex items-center justify-between text-xs">
                <span class="text-slate-500 dark:text-slate-400 font-medium">{{ f.label }}</span>
                <button @click="copyText(getLinkByFormat(image, f.key), `已复制 ${f.label}`)" class="text-indigo-600 dark:text-indigo-400 hover:underline inline-flex items-center gap-1 font-medium">
                  <Copy class="w-3 h-3" /> 复制
                </button>
              </div>
              <input readonly :value="getLinkByFormat(image, f.key)" @click="$event.target.select(); copyText(getLinkByFormat(image, f.key), `已复制 ${f.label}`)" class="w-full px-2.5 py-1.5 text-xs font-mono rounded-lg bg-slate-50 dark:bg-slate-800/80 border border-slate-200 dark:border-slate-700 text-slate-700 dark:text-slate-300 cursor-pointer focus:outline-none" />
            </div>
          </div>
        </div>

        <a :href="image.links?.url" target="_blank" rel="noopener" class="w-full py-2 rounded-xl border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 text-xs font-medium flex items-center justify-center gap-1.5 transition">
          <ExternalLink class="w-3.5 h-3.5" /> 在新标签页打开原图
        </a>
      </div>
    </div>
  </div>
</template>
