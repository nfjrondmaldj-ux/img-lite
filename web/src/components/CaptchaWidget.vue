<script setup>
import { onMounted, ref, watch } from 'vue'
import { RefreshCw } from 'lucide-vue-next'
import { apiFetch } from '../api'

const props = defineProps({
  provider: { type: String, default: 'builtin' }, // 'builtin' | 'turnstile' | 'off'
  siteKey: { type: String, default: '' }
})
const emit = defineEmits(['change'])

const captchaId = ref('')
const captchaImage = ref('')
const codeInput = ref('')
const turnstileEl = ref(null)
let widgetId = null
let refreshSequence = 0

async function refresh() {
  if (props.provider === 'builtin') {
    const seq = ++refreshSequence
    codeInput.value = ''
    captchaId.value = ''
    captchaImage.value = ''
    emitVal()
    try {
      const res = await apiFetch('/api/app/captcha')
      if (seq !== refreshSequence || props.provider !== 'builtin') return
      captchaId.value = res.captcha_id
      captchaImage.value = res.image_url
      emitVal()
    } catch (_) {}
  } else if (props.provider === 'turnstile' && window.turnstile && widgetId !== null) {
    emitVal('')
    window.turnstile.reset(widgetId)
  }
}

function emitVal(turnstileToken = '') {
  emit('change', {
    captcha_id: captchaId.value,
    captcha_code: codeInput.value,
    turnstile_token: turnstileToken
  })
}

function mountTurnstile() {
  if (props.provider !== 'turnstile' || !props.siteKey) return
  const renderFn = () => {
    if (!turnstileEl.value || !window.turnstile) return
    turnstileEl.value.innerHTML = ''
    widgetId = window.turnstile.render(turnstileEl.value, {
      sitekey: props.siteKey,
      callback: token => emitVal(token),
      'expired-callback': () => emitVal('')
    })
  }
  if (window.turnstile) {
    renderFn()
  } else {
    let s = document.getElementById('cf-turnstile-js')
    if (!s) {
      s = document.createElement('script')
      s.id = 'cf-turnstile-js'
      s.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
      s.async = true
      s.onload = renderFn
      document.head.appendChild(s)
    } else {
      s.addEventListener('load', renderFn)
    }
  }
}

watch(codeInput, () => emitVal())
watch(() => props.provider, () => {
  if (props.provider === 'builtin') refresh()
  else if (props.provider === 'turnstile') setTimeout(mountTurnstile, 50)
})

onMounted(() => {
  if (props.provider === 'builtin') refresh()
  else if (props.provider === 'turnstile') mountTurnstile()
})

defineExpose({ refresh })
</script>

<template>
  <div v-if="provider === 'builtin'" class="flex items-center gap-2">
    <input
      v-model="codeInput"
      required
      maxlength="6"
      placeholder="输入右侧图形验证码"
      class="flex-1 px-3.5 py-2 text-sm font-mono uppercase rounded-xl border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/70 focus:outline-none focus:ring-2 focus:ring-indigo-500"
    />
    <img
      v-if="captchaImage"
      :src="captchaImage"
      alt="验证码"
      @click="refresh"
      title="点击刷新验证码"
      class="h-10 rounded-xl border border-slate-200 dark:border-slate-700 cursor-pointer shrink-0 select-none"
    />
    <button type="button" @click="refresh" class="p-2 rounded-xl hover:bg-slate-100 dark:hover:bg-slate-800 text-slate-400" title="换一张">
      <RefreshCw class="w-4 h-4" />
    </button>
  </div>

  <div v-else-if="provider === 'turnstile'" class="flex justify-center py-1">
    <div ref="turnstileEl"></div>
  </div>
</template>
