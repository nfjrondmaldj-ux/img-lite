<script setup>
import { computed, onMounted, reactive, ref, watch } from 'vue'
import {
  Search, FolderPlus, Share2, Trash2, Copy, Lock, Globe,
  CheckSquare, Square, FolderInput, ChevronLeft, ChevronRight, Edit3, Users
} from 'lucide-vue-next'
import { FORMAT_OPTIONS, apiFetch, copyText, formatBytes, getLinkByFormat, notify } from '../api'
import LightboxModal from './LightboxModal.vue'

const props = defineProps({
  user: Object,
  siteBaseUrl: String
})
const emit = defineEmits(['changed'])

const loading = ref(false)
const albums = ref([])
const images = ref([])
const total = ref(0)
const selectedKeys = ref([])
const activeImage = ref(null)

// Admin multi-user & guest scope selector
const scopeValue = ref('mine') // 'mine' | 'guest' | 'all' | 'user:<id>'
const galleryUsers = ref([])
const guestTotalCount = ref(0)

const filter = reactive({
  album_id: 0,
  visibility: '',
  keyword: '',
  page: 1,
  per_page: 40
})

const showAlbumModal = ref(false)
const albumForm = reactive({ id: 0, name: '', description: '' })

const showShareModal = ref(false)
const shareForm = reactive({ album_id: 0, password: '', expire_days: 0 })
const createdShareURL = ref('')

const batchTargetAlbum = ref('')

const isAdmin = computed(() => props.user?.role === 'admin')
const totalPages = computed(() => Math.max(1, Math.ceil(total.value / filter.per_page)))
const currentAlbum = computed(() => albums.value.find(a => a.id === filter.album_id))

const parsedScope = computed(() => {
  if (scopeValue.value.startsWith('user:')) {
    return { scope: 'user', user_id: Number(scopeValue.value.slice(5)) || 0 }
  }
  return { scope: scopeValue.value, user_id: 0 }
})

async function loadAdminUsers() {
  if (!isAdmin.value) return
  try {
    const res = await apiFetch('/api/app/admin/gallery-users')
    galleryUsers.value = (res.users || []).filter(u => u.id !== props.user?.id)
    guestTotalCount.value = res.guest_count || 0
  } catch (_) {}
}

async function loadAlbums() {
  try {
    const { scope, user_id } = parsedScope.value
    if (scope === 'guest' || scope === 'all') {
      albums.value = []
      return
    }
    const qs = scope === 'user' && user_id > 0 ? `?user_id=${user_id}` : ''
    albums.value = await apiFetch(`/api/app/albums${qs}`)
  } catch (_) {}
}

async function loadImages() {
  loading.value = true
  try {
    const { scope, user_id } = parsedScope.value
    const qs = new URLSearchParams({
      page: String(filter.page),
      per_page: String(filter.per_page),
      album_id: String(filter.album_id),
      visibility: filter.visibility,
      keyword: filter.keyword,
      scope
    })
    if (user_id > 0) qs.set('user_id', String(user_id))
    const res = await apiFetch(`/api/app/images?${qs}`)
    images.value = res.items || []
    total.value = res.total || 0
    selectedKeys.value = []
  } catch (e) {
    notify(e.message, 'error')
  } finally {
    loading.value = false
  }
}

watch(scopeValue, async () => {
  filter.album_id = 0
  filter.page = 1
  await Promise.all([loadAlbums(), loadImages()])
})

watch(() => [filter.album_id, filter.visibility], () => {
  filter.page = 1
  loadImages()
})

function filterByIP(ip) {
  if (!ip) return
  filter.keyword = ip
  filter.page = 1
  loadImages()
}

function toggleSelect(key) {
  const idx = selectedKeys.value.indexOf(key)
  if (idx >= 0) selectedKeys.value.splice(idx, 1)
  else selectedKeys.value.push(key)
}

function selectAllPage() {
  if (selectedKeys.value.length === images.value.length) {
    selectedKeys.value = []
  } else {
    selectedKeys.value = images.value.map(i => i.key)
  }
}

function batchCopy(fmt) {
  const map = new Map(images.value.map(i => [i.key, i]))
  const lines = selectedKeys.value.map(k => map.get(k)).filter(Boolean).map(i => getLinkByFormat(i, fmt))
  const fmtObj = FORMAT_OPTIONS.find(f => f.key === fmt)
  copyText(lines.join('\n'), `已按选中顺序复制 ${lines.length} 张 ${fmtObj?.label || fmt}`)
}

async function batchSetVisibility(vis) {
  if (!selectedKeys.value.length) return
  try {
    await apiFetch('/api/app/images/batch', {
      method: 'PATCH',
      body: { keys: selectedKeys.value, visibility: vis }
    })
    notify(`已更新 ${selectedKeys.value.length} 张图片权限`)
    loadImages()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function batchMoveAlbum() {
  if (batchTargetAlbum.value === '' || !selectedKeys.value.length) return
  const targetID = Number(batchTargetAlbum.value)
  try {
    await apiFetch('/api/app/images/batch', {
      method: 'PATCH',
      body: { keys: selectedKeys.value, album_id: targetID }
    })
    notify('已批量移动至目标相册')
    batchTargetAlbum.value = ''
    await Promise.all([loadAlbums(), loadImages()])
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function batchDelete() {
  if (!selectedKeys.value.length) return
  if (!confirm(`确定彻底删除选中的 ${selectedKeys.value.length} 张图片及底层存储文件吗？不可恢复！`)) return
  try {
    const res = await apiFetch('/api/app/images/delete', {
      method: 'POST',
      body: { keys: selectedKeys.value }
    })
    notify(`已删除 ${res.deleted} 张图片`)
    emit('changed')
    await Promise.all([loadAdminUsers(), loadAlbums(), loadImages()])
  } catch (e) {
    notify(e.message, 'error')
  }
}

function openCreateAlbum() {
  albumForm.id = 0
  albumForm.name = ''
  albumForm.description = ''
  showAlbumModal.value = true
}

function openEditAlbum(al) {
  albumForm.id = al.id
  albumForm.name = al.name
  albumForm.description = al.description || ''
  showAlbumModal.value = true
}

async function saveAlbum() {
  try {
    if (albumForm.id > 0) {
      await apiFetch(`/api/app/albums/${albumForm.id}`, { method: 'PUT', body: albumForm })
      notify('相册已更新')
    } else {
      await apiFetch('/api/app/albums', { method: 'POST', body: albumForm })
      notify('相册创建成功')
    }
    showAlbumModal.value = false
    loadAlbums()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function removeAlbum(al) {
  if (!confirm(`确定删除相册「${al.name}」吗？（相册内的图片不会被删除，会归入未分类）`)) return
  try {
    await apiFetch(`/api/app/albums/${al.id}`, { method: 'DELETE' })
    notify('相册已移除')
    if (filter.album_id === al.id) filter.album_id = 0
    loadAlbums()
    loadImages()
  } catch (e) {
    notify(e.message, 'error')
  }
}

function openShareModal(al) {
  shareForm.album_id = al.id
  shareForm.password = ''
  shareForm.expire_days = 0
  createdShareURL.value = ''
  showShareModal.value = true
}

async function createShare() {
  try {
    const res = await apiFetch('/api/app/shares', { method: 'POST', body: shareForm })
    createdShareURL.value = `${props.siteBaseUrl}/s/${res.code}`
    await copyText(createdShareURL.value, '分享链接已生成并自动复制！')
  } catch (e) {
    notify(e.message, 'error')
  }
}

onMounted(() => {
  loadAdminUsers()
  loadAlbums()
  loadImages()
})
</script>

<template>
  <div class="space-y-4">
    <!-- Album Tabs & Search Bar -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-4 space-y-3.5 shadow-xs">
      <!-- Album Pills (shown when viewing own or specific user's library) -->
      <div v-if="parsedScope.scope === 'mine' || parsedScope.scope === 'user'" class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex flex-wrap items-center gap-1.5">
          <button @click="filter.album_id = 0"
            :class="filter.album_id === 0 ? 'bg-indigo-600 text-white' : 'bg-slate-100 dark:bg-slate-800 text-slate-700 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'"
            class="px-3 py-1.5 rounded-xl text-xs font-medium transition">
            全部图片
          </button>
          <button @click="filter.album_id = -1"
            :class="filter.album_id === -1 ? 'bg-indigo-600 text-white' : 'bg-slate-100 dark:bg-slate-800 text-slate-700 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'"
            class="px-3 py-1.5 rounded-xl text-xs font-medium transition">
            未分类
          </button>
          <button v-for="al in albums" :key="al.id" @click="filter.album_id = al.id"
            :class="filter.album_id === al.id ? 'bg-indigo-600 text-white' : 'bg-slate-100 dark:bg-slate-800 text-slate-700 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'"
            class="px-3 py-1.5 rounded-xl text-xs font-medium transition inline-flex items-center gap-1.5">
            <span>{{ al.name }}</span>
            <span class="opacity-75 text-[11px]">({{ al.image_count }})</span>
          </button>
          <button v-if="parsedScope.scope === 'mine'" @click="openCreateAlbum" class="px-2.5 py-1.5 rounded-xl border border-dashed border-slate-300 dark:border-slate-700 hover:border-indigo-500 text-xs text-slate-600 dark:text-slate-300 inline-flex items-center gap-1 transition">
            <FolderPlus class="w-3.5 h-3.5" /> 新建相册
          </button>
        </div>

        <div v-if="currentAlbum" class="flex items-center gap-1.5">
          <button @click="openShareModal(currentAlbum)" class="px-3 py-1.5 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20 text-xs font-medium inline-flex items-center gap-1">
            <Share2 class="w-3.5 h-3.5" /> 公开/加密分享此相册
          </button>
          <button v-if="parsedScope.scope === 'mine'" @click="openEditAlbum(currentAlbum)" class="p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-slate-800 text-slate-500" title="编辑相册">
            <Edit3 class="w-3.5 h-3.5" />
          </button>
          <button @click="removeAlbum(currentAlbum)" class="p-1.5 rounded-lg hover:bg-rose-50 dark:hover:bg-rose-950/40 text-rose-500" title="删除相册">
            <Trash2 class="w-3.5 h-3.5" />
          </button>
        </div>
      </div>

      <!-- Filters & Multi-Scope Admin Switcher -->
      <div class="flex flex-wrap items-center justify-between gap-3 pt-1" :class="(parsedScope.scope === 'mine' || parsedScope.scope === 'user') ? 'border-t border-slate-100 dark:border-slate-800/80' : ''">
        <div class="flex flex-wrap items-center gap-2 flex-1 min-w-[240px]">
          <!-- Admin 4-Mode Library Scope Selector -->
          <div v-if="isAdmin" class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-xl border border-indigo-200 dark:border-indigo-800/60 bg-indigo-50/60 dark:bg-indigo-950/30">
            <Users class="w-3.5 h-3.5 text-indigo-600 dark:text-indigo-400 shrink-0" />
            <select v-model="scopeValue" class="bg-transparent text-xs font-medium text-indigo-800 dark:text-indigo-200 focus:outline-none">
              <option value="mine" class="text-slate-900">我的图库</option>
              <option value="guest" class="text-slate-900">仅看游客 / 临时用户 ({{ guestTotalCount }})</option>
              <option value="all" class="text-slate-900">全站所有图片 (含用户与游客)</option>
              <optgroup v-if="galleryUsers.length" label="查看指定注册用户" class="text-slate-900">
                <option v-for="gu in galleryUsers" :key="gu.id" :value="`user:${gu.id}`" class="text-slate-900">
                  @{{ gu.username }} ({{ gu.image_count }} 张)
                </option>
              </optgroup>
            </select>
          </div>

          <form @submit.prevent="filter.page = 1; loadImages()" class="relative flex-1 max-w-sm">
            <Search class="w-4 h-4 text-slate-400 absolute left-3 top-1/2 -translate-y-1/2" />
            <input v-model="filter.keyword" :placeholder="isAdmin ? '搜索文件名、短码、扩展名或上传 IP (回车)...' : '搜索原文件名、短码或扩展名 (回车)...'" class="w-full pl-9 pr-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 focus:outline-none focus:ring-2 focus:ring-indigo-500" />
          </form>

          <button v-if="filter.keyword" @click="filter.keyword = ''; filter.page = 1; loadImages()" class="text-xs text-indigo-500 hover:underline">
            清除搜索
          </button>

          <select v-model="filter.visibility" class="px-2.5 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
            <option value="">全部权限</option>
            <option value="public">公开外链</option>
            <option value="private">仅自己可见</option>
          </select>
        </div>

        <div class="flex items-center gap-2 text-xs text-slate-500">
          <button v-if="images.length" @click="selectAllPage" class="px-2.5 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 inline-flex items-center gap-1 font-medium text-slate-700 dark:text-slate-300">
            <CheckSquare v-if="selectedKeys.length === images.length" class="w-3.5 h-3.5 text-indigo-600" />
            <Square v-else class="w-3.5 h-3.5" />
            <span>{{ selectedKeys.length === images.length ? '取消全选' : '本页全选' }}</span>
          </button>
          <span>共 {{ total }} 张</span>
        </div>
      </div>
    </div>

    <!-- Batch Floating Bar -->
    <div v-if="selectedKeys.length" class="sticky top-16 z-20 bg-indigo-600 text-white rounded-2xl px-4 py-3 shadow-lg flex flex-wrap items-center justify-between gap-3">
      <div class="text-xs font-semibold">
        已按顺序选中 {{ selectedKeys.length }} 张图片
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button v-for="f in FORMAT_OPTIONS.slice(0, 4)" :key="f.key" @click="batchCopy(f.key)"
          class="px-2.5 py-1.5 rounded-xl bg-white/15 hover:bg-white/25 text-xs font-medium inline-flex items-center gap-1 transition">
          <Copy class="w-3.5 h-3.5" /> 复制 {{ f.short }}
        </button>

        <div v-if="albums.length" class="inline-flex items-center bg-white/15 rounded-xl px-2 py-1">
          <FolderInput class="w-3.5 h-3.5 mr-1" />
          <select v-model="batchTargetAlbum" @change="batchMoveAlbum" class="bg-transparent text-xs focus:outline-none text-white">
            <option value="" class="text-slate-900">移入相册...</option>
            <option value="0" class="text-slate-900">移出至未分类</option>
            <option v-for="al in albums" :key="al.id" :value="al.id" class="text-slate-900">{{ al.name }}</option>
          </select>
        </div>

        <button @click="batchSetVisibility('public')" class="px-2.5 py-1.5 rounded-xl bg-white/15 hover:bg-white/25 text-xs inline-flex items-center gap-1">
          <Globe class="w-3.5 h-3.5" /> 设公开
        </button>
        <button @click="batchSetVisibility('private')" class="px-2.5 py-1.5 rounded-xl bg-white/15 hover:bg-white/25 text-xs inline-flex items-center gap-1">
          <Lock class="w-3.5 h-3.5" /> 设私有
        </button>
        <button @click="batchDelete" class="px-2.5 py-1.5 rounded-xl bg-rose-500 hover:bg-rose-600 text-xs font-medium inline-flex items-center gap-1">
          <Trash2 class="w-3.5 h-3.5" /> 删除
        </button>
      </div>
    </div>

    <!-- Image Grid -->
    <div v-if="loading" class="py-24 text-center text-sm text-slate-400">正在加载图库...</div>
    <div v-else-if="!images.length" class="py-24 text-center bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl">
      <p class="text-sm text-slate-500">当前筛选条件下暂无图片</p>
    </div>

    <div v-else class="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 gap-3.5">
      <div v-for="img in images" :key="img.key"
        :class="selectedKeys.includes(img.key) ? 'ring-2 ring-indigo-600 border-indigo-600' : 'border-slate-200/80 dark:border-slate-800'"
        class="group bg-white dark:bg-slate-900 border rounded-xl overflow-hidden shadow-2xs hover:shadow-md transition relative flex flex-col">
        <!-- Thumbnail -->
        <div @click="activeImage = img" class="aspect-square bg-slate-100 dark:bg-slate-800/90 relative overflow-hidden cursor-pointer">
          <img :src="img.links?.thumbnail_url" :alt="img.origin_name" loading="lazy" class="w-full h-full object-cover group-hover:scale-105 transition duration-300" />

          <!-- Selection Badge -->
          <button @click.stop="toggleSelect(img.key)"
            :class="selectedKeys.includes(img.key) ? 'bg-indigo-600 text-white border-indigo-600 opacity-100' : 'bg-black/45 text-white border-white/60 opacity-85 sm:opacity-0 group-hover:opacity-100'"
            class="absolute top-2 left-2 w-6 h-6 rounded-lg border flex items-center justify-center text-xs font-bold transition">
            <span v-if="selectedKeys.includes(img.key)">{{ selectedKeys.indexOf(img.key) + 1 }}</span>
          </button>

          <!-- Format & Private badges -->
          <div class="absolute top-2 right-2 flex items-center gap-1">
            <span v-if="img.visibility === 'private'" class="px-1.5 py-0.5 rounded-md bg-amber-500/90 text-white text-[10px] font-medium inline-flex items-center gap-0.5">
              <Lock class="w-2.5 h-2.5" /> 私有
            </span>
            <span class="px-1.5 py-0.5 rounded-md bg-black/55 text-white text-[10px] font-mono uppercase">
              {{ img.extension }}
            </span>
          </div>

          <!-- Uploader Badge when viewing Guest / All / Other Users -->
          <div v-if="isAdmin && parsedScope.scope !== 'mine'" class="absolute bottom-2 left-2 right-2 flex items-center justify-between">
            <button
              v-if="!img.user_id"
              @click.stop="filterByIP(img.uploader_ip)"
              class="px-2 py-0.5 rounded-md bg-amber-600/85 hover:bg-amber-500 text-white text-[10px] font-medium truncate max-w-full"
              :title="`点击筛选此游客 IP (${img.uploader_ip}) 上传的所有图片`">
              游客 {{ img.uploader_ip ? `· ${img.uploader_ip}` : '' }}
            </button>
            <span v-else class="px-2 py-0.5 rounded-md bg-indigo-600/85 text-white text-[10px] font-medium truncate max-w-full">
              @{{ img.username }}
            </span>
          </div>
        </div>

        <!-- Meta & Quick Copy Footer -->
        <div class="p-2.5 flex flex-col gap-1.5">
          <div class="flex items-center justify-between gap-1 text-xs">
            <span class="truncate font-medium text-slate-700 dark:text-slate-200" :title="img.origin_name">{{ img.origin_name }}</span>
            <span class="text-[11px] text-slate-400 shrink-0">{{ formatBytes(img.size_bytes) }}</span>
          </div>
          <div class="grid grid-cols-3 gap-1">
            <button @click="copyText(img.links?.markdown, '已复制 Markdown')" class="py-1 rounded-md bg-slate-100 dark:bg-slate-800 hover:bg-indigo-600 hover:text-white text-[11px] font-medium transition">MD</button>
            <button @click="copyText(img.links?.bbcode, '已复制 BBCode')" class="py-1 rounded-md bg-slate-100 dark:bg-slate-800 hover:bg-indigo-600 hover:text-white text-[11px] font-medium transition">BBCode</button>
            <button @click="copyText(img.links?.url, '已复制图片直链')" class="py-1 rounded-md bg-slate-100 dark:bg-slate-800 hover:bg-indigo-600 hover:text-white text-[11px] font-medium transition">直链</button>
          </div>
        </div>
      </div>
    </div>

    <!-- Pagination -->
    <div v-if="totalPages > 1" class="flex items-center justify-center gap-3 pt-2">
      <button :disabled="filter.page <= 1" @click="filter.page--; loadImages()" class="px-3 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 disabled:opacity-40 text-xs inline-flex items-center gap-1">
        <ChevronLeft class="w-4 h-4" /> 上一页
      </button>
      <span class="text-xs text-slate-500">第 {{ filter.page }} / {{ totalPages }} 页</span>
      <button :disabled="filter.page >= totalPages" @click="filter.page++; loadImages()" class="px-3 py-1.5 rounded-xl border border-slate-200 dark:border-slate-700 disabled:opacity-40 text-xs inline-flex items-center gap-1">
        下一页 <ChevronRight class="w-4 h-4" />
      </button>
    </div>

    <!-- Create/Edit Album Modal -->
    <div v-if="showAlbumModal" @click.self="showAlbumModal = false" class="fixed inset-0 z-50 bg-black/60 flex items-center justify-center p-4">
      <div class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl max-w-sm w-full p-6 space-y-4">
        <h3 class="font-bold text-base">{{ albumForm.id ? '编辑相册' : '新建相册' }}</h3>
        <div class="space-y-3">
          <div>
            <label class="block text-xs text-slate-500 mb-1">相册名称</label>
            <input v-model="albumForm.name" required placeholder="例如：VPS 测评截图" class="w-full px-3 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-xs text-slate-500 mb-1">备注说明（选填）</label>
            <input v-model="albumForm.description" placeholder="相册简介..." class="w-full px-3 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>
        <div class="flex justify-end gap-2">
          <button @click="showAlbumModal = false" class="px-4 py-2 rounded-xl text-xs text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800">取消</button>
          <button @click="saveAlbum" class="px-4 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium">保存</button>
        </div>
      </div>
    </div>

    <!-- Create Album Share Modal -->
    <div v-if="showShareModal" @click.self="showShareModal = false" class="fixed inset-0 z-50 bg-black/60 flex items-center justify-center p-4">
      <div class="bg-white dark:bg-slate-900 border border-slate-200 dark:border-slate-800 rounded-2xl max-w-md w-full p-6 space-y-4">
        <h3 class="font-bold text-base">生成相册分享链接</h3>
        <div class="space-y-3">
          <div>
            <label class="block text-xs text-slate-500 mb-1">访问密码（留空则为公开画廊链接）</label>
            <input v-model="shareForm.password" placeholder="留空无需密码即可浏览" class="w-full px-3 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-xs text-slate-500 mb-1">有效期</label>
            <select v-model="shareForm.expire_days" class="w-full px-3 py-2 text-sm rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800">
              <option :value="0">永久有效</option>
              <option :value="1">1 天后过期</option>
              <option :value="7">7 天后过期</option>
              <option :value="30">30 天后过期</option>
            </select>
          </div>
          <div v-if="createdShareURL" class="p-3 rounded-xl bg-emerald-50 dark:bg-emerald-950/40 border border-emerald-200 dark:border-emerald-800/60 space-y-1.5">
            <div class="text-xs text-emerald-700 dark:text-emerald-300 font-medium">分享链接已生成：</div>
            <div class="flex items-center gap-2">
              <input readonly :value="createdShareURL" class="min-w-0 flex-1 px-2.5 py-1.5 text-xs font-mono rounded-lg bg-white dark:bg-slate-900 border border-emerald-200 dark:border-emerald-800" />
              <button @click="copyText(createdShareURL)" class="px-3 py-1.5 rounded-lg bg-emerald-600 text-white text-xs">复制</button>
            </div>
          </div>
        </div>
        <div class="flex justify-end gap-2">
          <button @click="showShareModal = false" class="px-4 py-2 rounded-xl text-xs text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800">关闭</button>
          <button v-if="!createdShareURL" @click="createShare" class="px-4 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium">立即生成链接</button>
        </div>
      </div>
    </div>

    <LightboxModal :image="activeImage" :is-admin="isAdmin" @close="activeImage = null" />
  </div>
</template>
