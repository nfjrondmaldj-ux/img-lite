import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as flush } from 'node:timers/promises'
import { createRenderer, createSSRApp, h, ssrContextKey } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'

const vite = await createServer({
  root: new URL('../', import.meta.url).pathname,
  configFile: false, plugins: [vue()],
  server: { middlewareMode: true, hmr: false, watch: null },
  optimizeDeps: { noDiscovery: true }
})
test.after(() => vite.close())

async function render(name, init, props = {}) {
  const { default: component } = await vite.ssrLoadModule(`/src/components/${name}.vue`)
  let state
  const app = createSSRApp({
    ...component,
    async setup(props, context) {
      state = component.setup(props, context)
      await init?.(state)
      return state
    }
  }, props)
  const html = await renderToString(app, {})
  return { ...state, html }
}

const eco = { mode: 'eco', max_pixels: 8000000, max_side: 4096, memory_mib: 320 }
const balanced = { mode: 'balanced', max_pixels: 16000000, max_side: 6144, memory_mib: 576 }
const config = { ...eco, queue_size: 2, wait_seconds: 2 }
const snapshot = {
  config, revision: 'a', active: 1, waiting: 2, max_upload_size_mb: 100, guest_max_upload_mb: 5,
  profiles: [eco, balanced], max_custom: { max_pixels: 16000000, max_side: 6144, memory_mib: 576 }
}

test('admin separates image resources from general saves and limits uploads to 100 MB', async t => {
  const puts = []
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    if (opts.method === 'PUT') puts.push(JSON.parse(opts.body))
    return Response.json({ data: { settings: { image_resources: config }, network_revision: 'net' } })
  })
  const general = await render('AdminView', s => s.loadSettings())
  await general.saveSettings()
  assert.ok(!('image_resources' in puts[0]), 'general PUT must omit image_resources')
  assert.equal(puts[0].network_revision, 'net')
  assert.ok(/登录用户单图上限[^<]*<\/label>\s*<input[^>]*min="1" max="100"/.test(general.html))
  const resources = await render('AdminView', s => { s.subTab.value = 'resources' })
  assert.ok(resources.html.includes('图片资源') && resources.html.includes('加载'), 'independent panel')
})

const endpoint = '/api/app/admin/image-resources'
function mockResources(t, data = snapshot) {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    requests.push([url, opts.method || 'GET', opts.body && JSON.parse(opts.body)])
    return Response.json({ data })
  })
  return requests
}

test('resource panel shows only offered profiles and saves six fields with its own revision', async t => {
  const data = { ...snapshot, config: { ...config, ignored: true } }
  const requests = mockResources(t, data)
  const view = await render('ImageResources', s => s.load())
  assert.deepEqual(requests, [[endpoint, 'GET', undefined]])
  for (const label of ['实际生效', '待保存', '处理中 1', '排队中 2', '100 MB', '5 MB', '4000 万', '未开放']) {
    assert.ok(view.html.includes(label), label)
  }
  assert.doesNotMatch(view.html, /value="high"/)
  view.draft.mode = 'high'
  await view.save()
  assert.equal(requests.length, 1)
  view.draft.mode = 'balanced'
  data.config = { ...config, ...balanced }
  data.revision = 'b'
  await view.save()
  assert.deepEqual(requests[1], [endpoint, 'PUT', { config: data.config, revision: 'a' }])
  assert.equal(view.current.value.revision, 'b')
  assert.equal(view.dirty.value, false)
})

test('custom and queue bounds reject non-integers and respect server maxima; estimates stay local', async t => {
  const requests = mockResources(t, { ...snapshot, max_custom: eco })
  const view = await render('ImageResources', async s => {
    await s.load()
    s.draft.mode = 'custom'
  })
  const custom = { ...config, mode: 'custom' }
  for (const [key, min, max] of [
    ['queue_size', 0, 2], ['wait_seconds', 1, 30], ['max_pixels', 1, eco.max_pixels],
    ['max_side', 1, eco.max_side], ['memory_mib', 64, eco.memory_mib]
  ]) {
    for (const value of [min - 1, max + 1, min + 0.5, '']) {
      Object.assign(view.draft, custom, { [key]: value })
      await view.save()
      assert.equal(requests.length, 1, `${key}=${value} must not save`)
    }
    assert.ok(view.html.includes(`name="${key}"`))
  }
  Object.assign(view.trial, { width: 1024, height: 1024, bytes: 1 })
  assert.equal(view.estimate.value, 49)
  assert.equal(requests.length, 1)
  Object.assign(view.draft, custom, { queue_size: 0, wait_seconds: 30, memory_mib: 64 })
  await view.save()
  assert.deepEqual(requests[1][2].config, { ...custom, queue_size: 0, wait_seconds: 30, memory_mib: 64 })
})

test('refresh keeps edits, updates live counters and blocks stale saves until reset', async t => {
  const data = { ...snapshot }
  const requests = mockResources(t, data)
  const view = await render('ImageResources', s => s.load())
  assert.ok(!view.html.includes('name="max_pixels"'))
  view.draft.wait_seconds = 8
  await view.load()
  assert.equal(view.draft.wait_seconds, 8)
  Object.assign(data, { active: 0, config: { ...config, ...balanced }, revision: 'b' })
  await view.load()
  assert.equal(view.current.value.active, 0)
  assert.equal(view.draft.mode, 'eco')
  assert.equal(view.draft.wait_seconds, 8)
  await view.save()
  assert.equal(requests.length, 3)
  view.reset()
  assert.equal(view.dirty.value, false)
  assert.equal(view.draft.mode, 'balanced')
  view.restoreLegacy()
  assert.deepEqual(view.pending.value, config)
  assert.equal(requests.length, 3)
})

test('invalid resources allow saving the unchanged eco fallback with the original revision', async t => {
  const data = { ...snapshot, invalid: true, revision: 'broken' }
  const requests = mockResources(t, data)
  const view = await render('ImageResources', s => s.load())
  assert.ok(view.html.includes('配置无效') && !view.html.includes('实际生效'))
  assert.match(view.html, /<button type="submit"(?![^>]*disabled(?:\s|>))[^>]*>[^<]*恢复[^<]*节能/)
  Object.assign(data, { invalid: false, revision: 'fixed' })
  await view.save()
  assert.deepEqual(requests[1], [endpoint, 'PUT', { config, revision: 'broken' }])
  assert.equal(view.current.value.invalid, false)
  assert.equal(view.canSave.value, false)
})

const renderer = createRenderer({ createElement: () => ({}), insert() {}, remove() {} })

function pendingUpload(t, poll) {
  const post = Promise.withResolvers()
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    requests.push({ url, ...opts })
    if (opts.method === 'POST') return post.promise
    return Response.json({ data: await poll() })
  })
  const file = new File(['image'], 'test.png', { type: 'image/png' })
  let finished
  return {
    requests, post, finished: () => finished,
    async render({ mounted = true, unmounted = false } = {}) {
      const { default: component } = await vite.ssrLoadModule('/src/components/UploadView.vue')
      t.mock.timers.enable({ apis: ['setTimeout'] })
      const originalWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
      Object.defineProperty(globalThis, 'window', { configurable: true, value: new EventTarget() })
      let state
      const start = () => {
        state.opts.auto_copy = false
        finished = state.handleFiles([file])
      }
      const app = renderer.createApp({
        ...component,
        setup(props, context) {
          state = component.setup(props, context)
          if (!mounted) start()
          return () => h('div')
        }
      })
      app.provide(ssrContextKey, {})
      t.after(() => {
        if (!unmounted) app.unmount()
        if (originalWindow) Object.defineProperty(globalThis, 'window', originalWindow)
        else delete globalThis.window
      })
      app.mount({})
      if (unmounted) app.unmount()
      if (mounted) start()
      return state
    }
  }
}

test('upload sends a random ID, polls only while pending and tolerates status errors', async t => {
  const states = ['receiving', 'waiting', 'unknown', 'processing']
  const upload = pendingUpload(t, () => {
    if (!states.length) throw new Error('status unavailable')
    return { state: states.shift() }
  })
  const view = await upload.render()
  const [request] = upload.requests
  assert.equal(request.url, '/api/app/upload')
  const id = request.headers['X-Upload-Id']
  assert.match(id, /^[0-9a-f]{32}$/)
  assert.equal(request.body.get('file').name, 'test.png')
  assert.equal(request.body.get('convert_webp'), 'true')
  assert.equal(view.queue.value[0].phase, 'receiving')
  t.mock.timers.tick(999)
  assert.equal(upload.requests.length, 1)
  const [item] = view.queue.value
  for (const phase of ['receiving', 'waiting', 'receiving', 'processing', 'processing']) {
    t.mock.timers.tick(2000)
    await flush()
    assert.equal(upload.requests.at(-1).url, `/api/app/upload-status/${id}`)
    assert.equal(upload.requests.at(-1).method || 'GET', 'GET')
    assert.equal(item.phase, phase)
    assert.equal(item.status, 'uploading')
  }
  upload.post.resolve(Response.json({ data: { id: 42 } }))
  await upload.finished()
  assert.equal(item.status, 'done')
  assert.equal(item.result.id, 42)
  t.mock.timers.tick(30000)
  assert.equal(upload.requests.length, 6)
})

for (const step of ['getRandomValues', 'AbortController', 'not mounted', 'unmounted']) {
  test(`upload sends one ordinary POST without status (${step})`, async t => {
    if (step === 'getRandomValues') {
      t.mock.method(crypto, step, () => { throw new Error('unavailable') })
    } else if (step === 'AbortController') {
      t.mock.method(globalThis, step, function () { throw new Error('unavailable') })
    }
    const upload = pendingUpload(t, () => { throw new Error('unexpected poll') })
    const view = await upload.render({ mounted: step !== 'not mounted', unmounted: step === 'unmounted' })
    assert.equal(upload.requests.length, 1)
    const [request] = upload.requests
    assert.equal(request.method, 'POST')
    assert.equal(request.url, '/api/app/upload')
    assert.equal(request.headers?.['X-Upload-Id'], undefined)
    upload.post.resolve({ ok: true, json: async () => ({ data: { id: 42 } }) })
    await upload.finished()
    t.mock.timers.tick(30000)
    assert.equal(upload.requests.length, 1)
    assert.equal(view.queue.value[0].status, 'done')
  })
}

test('failed POST stops an outstanding status request without overlapping polls', async t => {
  const poll = Promise.withResolvers()
  const upload = pendingUpload(t, () => poll.promise)
  const view = await upload.render()
  t.mock.timers.tick(30000)
  assert.equal(upload.requests.length, 2)
  upload.post.resolve(Response.json({ ok: false, message: 'queue full' }, { status: 429 }))
  await upload.finished()
  assert.equal(upload.requests[1].signal.aborted, true)
  poll.resolve({ state: 'waiting' })
  await flush()
  t.mock.timers.tick(30000)
  assert.equal(upload.requests.length, 2)
  assert.equal(view.queue.value[0].status, 'error')
  assert.equal(view.queue.value[0].error, 'queue full')
})
