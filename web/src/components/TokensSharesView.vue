<script setup>
import { onMounted, reactive, ref } from 'vue'
import { Key, Plus, Trash2, Download, Copy, Share2, ExternalLink, Lock, Shield, Send, Unlink } from 'lucide-vue-next'
import { apiFetch, copyText, formatTime, notify } from '../api'

const props = defineProps({
  user: Object,
  siteBaseUrl: String,
  canUploadOriginal: Boolean,
  tgBotEnabled: Boolean,
  tgBotUsername: String
})
const emit = defineEmits(['userUpdated'])

const tokens = ref([])
const shares = ref([])
const tokenName = ref('')
const newlyCreated = ref(null)
const tgBindInfo = ref(null) // { command, bot_username }

const pwdForm = reactive({ old_password: '', new_password: '', confirm: '' })

async function loadAll() {
  try {
    const [t, s] = await Promise.all([
      apiFetch('/api/app/tokens'),
      apiFetch('/api/app/shares')
    ])
    tokens.value = t || []
    shares.value = s || []
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function generateTGBindCode() {
  try {
    const res = await apiFetch('/api/app/tg/bind-code', { method: 'POST' })
    tgBindInfo.value = res
    await copyText(res.command, 'TG 绑定指令已复制，去电报发给机器人即可！')
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function setTGDefaultMode(wantOriginal) {
  if (!props.user || !props.canUploadOriginal) return
  try {
    await apiFetch('/api/app/profile/preferences', {
      method: 'PUT',
      body: {
        default_strategy_id: props.user.default_strategy_id || 0,
        preferences: {
          ...(props.user.preferences || {}),
          tg_default_original: wantOriginal
        }
      }
    })
    notify(wantOriginal ? '已设为：Telegram 默认保留无损原图' : '已设为：Telegram 默认转 WebP 压缩')
    emit('userUpdated')
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function unbindTG() {
  if (!confirm('确定解除当前 Telegram 账号绑定吗？')) return
  try {
    await apiFetch('/api/app/tg/unbind', { method: 'DELETE' })
    tgBindInfo.value = null
    notify('已解除 Telegram 绑定')
    emit('userUpdated')
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function createToken() {
  try {
    const res = await apiFetch('/api/app/tokens', {
      method: 'POST',
      body: { name: tokenName.value || 'PicList / ShareX 客户端' }
    })
    newlyCreated.value = res
    tokenName.value = ''
    await copyText(`Bearer ${res.token}`, 'Token 已生成并自动复制 (含 Bearer 前缀)')
    loadAll()
  } catch (e) {
    notify(e.message, 'error')
  }
}

function downloadSXCU() {
  if (!newlyCreated.value?.sxcu) return
  const blob = new Blob([JSON.stringify(newlyCreated.value.sxcu, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `${props.siteBaseUrl ? new URL(props.siteBaseUrl).hostname : 'img-lite'}.sxcu`
  a.click()
  URL.revokeObjectURL(url)
}

async function removeToken(id) {
  if (!confirm('吊销该 Token 后，使用此密钥的客户端将无法继续上传，确认吊销？')) return
  try {
    await apiFetch(`/api/app/tokens/${id}`, { method: 'DELETE' })
    notify('Token 已吊销')
    loadAll()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function removeShare(id) {
  try {
    await apiFetch(`/api/app/shares/${id}`, { method: 'DELETE' })
    notify('已取消该分享链接')
    loadAll()
  } catch (e) {
    notify(e.message, 'error')
  }
}

async function changePassword() {
  if (pwdForm.new_password.length < 6) return notify('新密码至少需要 6 位', 'error')
  if (pwdForm.new_password !== pwdForm.confirm) return notify('两次输入的新密码不一致', 'error')
  try {
    await apiFetch('/api/app/profile/password', {
      method: 'PUT',
      body: { old_password: pwdForm.old_password, new_password: pwdForm.new_password }
    })
    pwdForm.old_password = ''
    pwdForm.new_password = ''
    pwdForm.confirm = ''
    notify('登录密码修改成功')
  } catch (e) {
    notify(e.message, 'error')
  }
}

onMounted(loadAll)
</script>

<template>
  <div class="space-y-6">
    <!-- Telegram Bot Binding Card -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4 shadow-xs">
      <div class="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div>
          <h2 class="text-base font-bold flex items-center gap-2">
            <Send class="w-4 h-4 text-sky-500" />
            <span>Telegram 机器人直传绑定</span>
          </h2>
          <p class="text-xs text-slate-500 dark:text-slate-400 mt-0.5">
            绑定后直接给电报机器人发图即可入库，秒回点按即复制的 Markdown / BBCode / 直链（注：在电报发完全无损大图请在电报内选「以文件发送」）
          </p>
        </div>

        <div v-if="user?.tg_chat_id" class="flex items-center gap-2.5">
          <span class="px-3 py-1.5 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 text-xs font-medium">
            🟢 已绑定 {{ user.tg_username ? `@${user.tg_username}` : `ChatID: ${user.tg_chat_id}` }}
          </span>
          <button @click="unbindTG" class="px-3 py-1.5 rounded-xl border border-rose-200 dark:border-rose-800/60 text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-950/30 text-xs inline-flex items-center gap-1">
            <Unlink class="w-3.5 h-3.5" /> 解绑
          </button>
        </div>
        <div v-else class="flex items-center gap-2">
          <button v-if="tgBotEnabled" @click="generateTGBindCode" class="px-3.5 py-2 rounded-xl bg-sky-600 hover:bg-sky-500 text-white text-xs font-medium inline-flex items-center gap-1.5">
            <Send class="w-3.5 h-3.5" /> 生成 TG 绑定口令
          </button>
          <span v-else class="text-xs text-slate-400">
            {{ user?.role === 'admin' ? '请先在「系统管理 → Telegram 机器人」填入 Bot Token 并开启' : '管理员暂未开启 Telegram 机器人' }}
          </span>
        </div>
      </div>

      <!-- Per-user TG Default Mode Toggle (visible to users with original-image permission) -->
      <div class="pt-3 border-t border-slate-100 dark:border-slate-800 flex flex-wrap items-center justify-between gap-3 text-xs">
        <div class="text-slate-600 dark:text-slate-300">
          <span class="font-medium">Telegram 默认上传处理模式：</span>
          <span class="text-slate-400">（也可直接在电报对机器人发 <code class="font-mono">/mode</code> 随时切换，或单次发图附言 <code class="font-mono">/raw</code> / <code class="font-mono">/webp</code> 临时覆盖）</span>
        </div>
        <div v-if="canUploadOriginal" class="inline-flex rounded-xl p-1 bg-slate-100 dark:bg-slate-800 border border-slate-200/80 dark:border-slate-700">
          <button type="button" @click="setTGDefaultMode(false)"
            :class="!user?.preferences?.tg_default_original ? 'bg-white dark:bg-slate-900 text-indigo-600 dark:text-indigo-400 shadow-2xs font-semibold' : 'text-slate-500 hover:text-slate-700 dark:hover:text-slate-300'"
            class="px-3 py-1 rounded-lg transition">
            ⚡ 默认转 WebP 压缩
          </button>
          <button type="button" @click="setTGDefaultMode(true)"
            :class="user?.preferences?.tg_default_original ? 'bg-white dark:bg-slate-900 text-emerald-600 dark:text-emerald-400 shadow-2xs font-semibold' : 'text-slate-500 hover:text-slate-700 dark:hover:text-slate-300'"
            class="px-3 py-1 rounded-lg transition">
            💎 默认保留原图 (净除EXIF)
          </button>
        </div>
        <span v-else class="px-2.5 py-1 rounded-lg bg-slate-100 dark:bg-slate-800 text-slate-400">
          🔒 当前账号无原图权限，固定为 WebP 压缩
        </span>
      </div>

      <div v-if="tgBindInfo" class="p-4 rounded-xl bg-sky-50/80 dark:bg-sky-950/30 border border-sky-200 dark:border-sky-800/60 space-y-2 text-xs">
        <div class="font-medium text-sky-900 dark:text-sky-200">
          请在 5 分钟内向机器人
          <a v-if="tgBindInfo.bot_username" :href="`https://t.me/${tgBindInfo.bot_username}`" target="_blank" class="underline font-bold">@{{ tgBindInfo.bot_username }}</a>
          发送以下绑定口令（完成后点击刷新状态）：
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <code class="px-3 py-1.5 rounded-lg bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 font-mono text-sm font-bold">{{ tgBindInfo.command }}</code>
          <button @click="copyText(tgBindInfo.command, '已复制绑定口令')" class="px-3 py-1.5 rounded-lg bg-sky-600 text-white font-medium inline-flex items-center gap-1">
            <Copy class="w-3.5 h-3.5" /> 复制口令
          </button>
          <a v-if="tgBindInfo.bot_username" :href="`https://t.me/${tgBindInfo.bot_username}`" target="_blank" class="px-3 py-1.5 rounded-lg border border-sky-300 dark:border-sky-700 text-sky-700 dark:text-sky-300 inline-flex items-center gap-1">
            <ExternalLink class="w-3.5 h-3.5" /> 打开 Telegram 机器人
          </a>
          <button @click="emit('userUpdated'); tgBindInfo = null" class="px-3 py-1.5 rounded-lg hover:bg-sky-100 dark:hover:bg-sky-900/50 text-sky-700 dark:text-sky-300">
            我已发送，刷新状态
          </button>
        </div>
      </div>
    </div>

    <!-- API Tokens & PicList / ShareX Integration -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-5 shadow-xs">
      <div class="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div>
          <h2 class="text-base font-bold flex items-center gap-2">
            <Key class="w-4 h-4 text-indigo-500" />
            <span>客户端 API 密钥（兼容兰空 Lsky Pro v2 / PicList / ShareX）</span>
          </h2>
          <p class="text-xs text-slate-500 dark:text-slate-400 mt-0.5">
            原生兼容兰空 v2 标准接口 <code class="font-mono break-all px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800">{{ siteBaseUrl }}/api/v1/upload</code>，PicList / PicGo 选 Lsky Pro 插件即插即用
          </p>
        </div>

        <form @submit.prevent="createToken" class="flex items-center gap-2">
          <input v-model="tokenName" placeholder="备注名称（如：家里台式机）" class="px-3 py-1.5 text-xs rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 min-w-0 w-44" />
          <button type="submit" class="px-3.5 py-1.5 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium inline-flex items-center gap-1 shrink-0">
            <Plus class="w-3.5 h-3.5" /> 生成新 Token
          </button>
        </form>
      </div>

      <!-- Newly Created Token Banner -->
      <div v-if="newlyCreated" class="p-4 rounded-xl bg-indigo-50/80 dark:bg-indigo-950/40 border border-indigo-200 dark:border-indigo-800/70 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-xs font-semibold text-indigo-800 dark:text-indigo-200">请妥善保存新生成的密钥（关闭页面后不再显示明文）：</span>
          <button v-if="newlyCreated.sxcu" @click="downloadSXCU" class="px-3 py-1.5 rounded-lg bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-medium inline-flex items-center gap-1.5">
            <Download class="w-3.5 h-3.5" /> 一键下载 ShareX (.sxcu) 配置文件
          </button>
          <span v-else class="text-xs">未确定主站地址，无法导出 ShareX 配置。请联系管理员设置站点基址。</span>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-2.5 text-xs">
          <div class="p-2.5 rounded-lg bg-white dark:bg-slate-900 border border-indigo-100 dark:border-indigo-900/60 flex items-center justify-between gap-2">
            <div class="min-w-0">
              <div class="text-[11px] text-slate-400">PicList / PicGo Lsky 插件 Auth Token（含 Bearer）</div>
              <code class="font-mono text-xs truncate block">Bearer {{ newlyCreated.token }}</code>
            </div>
            <button @click="copyText(`Bearer ${newlyCreated.token}`, '已复制 Bearer Token')" class="px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800 hover:bg-indigo-600 hover:text-white shrink-0">
              复制
            </button>
          </div>
          <div class="p-2.5 rounded-lg bg-white dark:bg-slate-900 border border-indigo-100 dark:border-indigo-900/60 flex items-center justify-between gap-2">
            <div class="min-w-0">
              <div class="text-[11px] text-slate-400">纯密钥值（不含 Bearer）</div>
              <code class="font-mono text-xs truncate block">{{ newlyCreated.token }}</code>
            </div>
            <button @click="copyText(newlyCreated.token, '已复制纯 Token')" class="px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800 hover:bg-indigo-600 hover:text-white shrink-0">
              复制
            </button>
          </div>
        </div>
        <div class="text-[11px] text-slate-500 dark:text-slate-400">
          PicList 填写提示：版本选 <b>V2</b>，Server 填 <code class="font-mono break-all">{{ siteBaseUrl || '请先配置站点基址' }}</code>（末尾不带斜杠），Auth Token 填 <code class="font-mono">Bearer 你的密钥</code>，Strategy ID 留空或填 <code class="font-mono">1</code>。
        </div>
      </div>

      <!-- Existing Tokens Table -->
      <div v-if="!tokens.length" class="text-xs text-slate-400 py-4 text-center">暂未创建客户端 API Token</div>
      <div v-else class="overflow-x-auto">
        <table class="w-full text-xs text-left">
          <thead class="text-slate-400 border-b border-slate-100 dark:border-slate-800">
            <tr>
              <th class="py-2 font-medium">客户端备注</th>
              <th class="py-2 font-medium">前缀标识</th>
              <th class="py-2 font-medium">最近调用</th>
              <th class="py-2 font-medium">创建时间</th>
              <th class="py-2 font-medium text-right">操作</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
            <tr v-for="t in tokens" :key="t.id">
              <td class="py-2.5 font-medium">{{ t.name }}</td>
              <td class="py-2.5 font-mono text-slate-500">{{ t.token_prefix }}</td>
              <td class="py-2.5 text-slate-500">{{ t.last_used_at ? formatTime(t.last_used_at) : '尚未使用' }}</td>
              <td class="py-2.5 text-slate-500">{{ formatTime(t.created_at) }}</td>
              <td class="py-2.5 text-right">
                <button @click="removeToken(t.id)" class="text-rose-500 hover:underline inline-flex items-center gap-1">
                  <Trash2 class="w-3.5 h-3.5" /> 吊销
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- Active Album Shares -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4 shadow-xs">
      <h2 class="text-base font-bold flex items-center gap-2">
        <Share2 class="w-4 h-4 text-emerald-500" />
        <span>我的相册分享链接</span>
      </h2>
      <div v-if="!shares.length" class="text-xs text-slate-400 py-4 text-center">
        暂无分享链接（可在「我的图库」选中某个相册后点击「公开/加密分享此相册」生成）
      </div>
      <div v-else class="overflow-x-auto">
        <table class="w-full text-xs text-left">
          <thead class="text-slate-400 border-b border-slate-100 dark:border-slate-800">
            <tr>
              <th class="py-2 font-medium">相册名称</th>
              <th class="py-2 font-medium">保护状态</th>
              <th class="py-2 font-medium">浏览次数</th>
              <th class="py-2 font-medium">到期时间</th>
              <th class="py-2 font-medium text-right">操作</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
            <tr v-for="sh in shares" :key="sh.id">
              <td class="py-2.5 font-medium">{{ sh.album_name || `相册 #${sh.album_id}` }}</td>
              <td class="py-2.5">
                <span v-if="sh.has_password" class="px-2 py-0.5 rounded-full bg-amber-500/10 text-amber-600 dark:text-amber-400 inline-flex items-center gap-1">
                  <Lock class="w-3 h-3" /> 密码保护
                </span>
                <span v-else class="px-2 py-0.5 rounded-full bg-emerald-500/10 text-emerald-600 dark:text-emerald-400">公开画廊</span>
              </td>
              <td class="py-2.5 text-slate-500">{{ sh.views }} 次</td>
              <td class="py-2.5 text-slate-500">{{ sh.expires_at ? formatTime(sh.expires_at) : '永久有效' }}</td>
              <td class="py-2.5 text-right space-x-3">
                <button @click="copyText(`${siteBaseUrl}/s/${sh.code}`, '已复制分享链接')" class="text-indigo-600 dark:text-indigo-400 hover:underline inline-flex items-center gap-1">
                  <Copy class="w-3 h-3" /> 复制链接
                </button>
                <a :href="`${siteBaseUrl}/s/${sh.code}`" target="_blank" rel="noopener noreferrer" class="text-slate-500 hover:text-indigo-500 inline-flex items-center gap-0.5">
                  <ExternalLink class="w-3 h-3" /> 预览
                </a>
                <button @click="removeShare(sh.id)" class="text-rose-500 hover:underline inline-flex items-center gap-0.5">
                  <Trash2 class="w-3 h-3" /> 取消
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- Password Security -->
    <div class="bg-white dark:bg-slate-900 border border-slate-200/80 dark:border-slate-800 rounded-2xl p-6 space-y-4 shadow-xs max-w-lg">
      <h2 class="text-base font-bold flex items-center gap-2">
        <Shield class="w-4 h-4 text-indigo-500" />
        <span>修改账号密码</span>
      </h2>
      <form @submit.prevent="changePassword" class="space-y-3 text-xs">
        <div>
          <label class="block text-slate-500 mb-1">当前密码</label>
          <input v-model="pwdForm.old_password" type="password" required class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="block text-slate-500 mb-1">新密码（至少 6 位）</label>
            <input v-model="pwdForm.new_password" type="password" required class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
          <div>
            <label class="block text-slate-500 mb-1">确认新密码</label>
            <input v-model="pwdForm.confirm" type="password" required class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800" />
          </div>
        </div>
        <button type="submit" class="px-4 py-2 rounded-xl bg-indigo-600 hover:bg-indigo-500 text-white font-medium">保存新密码</button>
      </form>
    </div>
  </div>
</template>
