import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as flush } from 'node:timers/promises'
import { createRenderer, createSSRApp, h, ref, ssrContextKey } from 'vue'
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


test('GIF limits are independent of the static preset and checked before saving', async t => {
  const data = { ...snapshot, config: { ...config, gif_frames: 100, gif_work: 24000000 } }
  t.mock.method(globalThis, 'fetch', async () => Response.json({ data }))
  const state = await render('ImageResources', s => s.load())
  assert.match(state.html, /GIF/)
  state.draft.gif_frames = 300
  state.draft.gif_work = 100000000
  assert.equal(state.pending.value.gif_frames, 300)
  assert.equal(state.pending.value.mode, 'eco')
  assert.ok(state.canSave.value)
  state.draft.gif_frames++
  assert.ok(!state.canSave.value)
  state.restoreLegacy()
  assert.equal(state.pending.value.gif_work, 24000000)
})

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

const renderer = createRenderer({
  createElement: () => ({}),
  patchProp() {},
  insert(node, parent) { node.parent = parent },
  parentNode: node => node.parent,
  nextSibling: () => null,
  remove() {}
})

function pendingUpload(t, poll) {
  const post = Promise.withResolvers()
  const requests = []
  const events = []
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    if (url === '/api/app/albums') return Response.json({ data: [{ id: 9, name: 'fixture album' }] })
    requests.push({ url, ...opts })
    if (url === '/api/app/upload-url') return (await post.promise).clone()
    if (opts.method === 'POST') return post.promise
    if (opts.method === 'PUT') return Response.json({ ok: false, message: 'fixture save failed' }, { status: 500 })
    return Response.json({ data: await poll() })
  })
  const file = new File(['image'], 'test.png', { type: 'image/png' })
  let finished
  return {
    requests, post, events, finished: () => finished,
    async render({ mounted = true, unmounted = false, user = null, files = [file], props = {}, startImmediately = true } = {}) {
      const { default: component } = await vite.ssrLoadModule('/src/components/UploadView.vue')
      t.mock.timers.enable({ apis: ['setTimeout'] })
      const originalWindow = Object.getOwnPropertyDescriptor(globalThis, 'window')
      Object.defineProperty(globalThis, 'window', { configurable: true, value: new EventTarget() })
      let state
      const start = () => {
        state.opts.auto_copy = false
        finished = state.handleFiles(files)
      }
      const child = {
        ...component,
        setup(props, context) {
          state = component.setup(props, context)
          if (!mounted) start()
          return () => h('div')
        }
      }
      const app = renderer.createApp({ render: () => h(child, {
        ...props,
        user: user?.value ?? null,
        onSessionInvalid: () => events.push('session-invalid'),
        onUploaded: () => events.push('uploaded')
      }) })
      this.unmount = () => {
        app.unmount()
        unmounted = true
      }
      app.provide(ssrContextKey, {})
      t.after(() => {
        if (!unmounted) app.unmount()
        if (originalWindow) Object.defineProperty(globalThis, 'window', originalWindow)
        else delete globalThis.window
      })
      app.mount({})
      if (unmounted) this.unmount()
      if (mounted && startImmediately) start()
      return state
    }
  }
}

const fetchedKey = 'abcdefghijkmnpqrstuvwxyz23'
const fetchedImage = { id: 1, key: fetchedKey, links: { url: `https://i.test/${fetchedKey}.webp` } }

async function urlBatch(t, urls, strategies = [{ id: 4 }]) {
  const batch = pendingUpload(t, () => 'waiting')
  const user = ref({ id: 7 })
  const view = await batch.render({ user, props: { strategies, canUrlFetch: true, canUploadOriginal: true }, startImmediately: false })
  view.opts.auto_copy = false
  view.urlInput.value = urls.join('\n')
  const posts = () => batch.requests.filter(r => r.url === '/api/app/upload-url')
  return { ...batch, user, view, posts }
}

test('URL batch uses submit-time options for every request', async t => {
  const urls = ['https://e.test/a', 'https://e.test/b']
  const { view, posts, post } = await urlBatch(t, urls)
  const initial = { strategy_id: 4, album_id: 3, visibility: 'private', convert_webp: false, watermark: true }
  Object.assign(view.opts, initial)
  const done = view.handleURLs()
  assert.equal(posts().length, 1)
  Object.assign(view.opts, { strategy_id: 9, album_id: 8, visibility: 'public', convert_webp: true, watermark: false })
  post.resolve(Response.json({ data: fetchedImage }))
  await done
  assert.deepEqual(posts().map(r => JSON.parse(r.body)), urls.map(url => ({ url, ...initial })))
  assert.deepEqual(posts().map(r => r.headers['X-Upload-Owner']), ['7', '7'])
  assert.equal(view.urlInput.value, '')
})

test('URL batch pins the visible default before the first request', async t => {
  const strategies = [{ id: 2 }, { id: 7, is_default: true }]
  const { view, posts, post } = await urlBatch(t, ['https://e.test/a', 'https://e.test/b'], strategies)
  const done = view.handleURLs()
  strategies.pop()
  post.resolve(Response.json({ data: fetchedImage }))
  await done
  assert.deepEqual(posts().map(r => JSON.parse(r.body).strategy_id), [7, 7])
})

test('URL batch without available storage keeps input and sends nothing', async t => {
  const url = 'https://e.test/a'
  const { view, posts, post } = await urlBatch(t, [url], [])
  post.resolve(Response.json({ data: fetchedImage }))
  await view.handleURLs()
  assert.equal(posts().length, 0)
  assert.equal(view.urlInput.value, url)
})

for (const [name, response] of [
  ['empty', new Response(null, { status: 204 })],
  ['non-JSON', new Response('<html>login</html>')],
  ['missing data', Response.json({ ok: true })],
  ['missing key', Response.json({ data: {} })],
  ['blank key', Response.json({ data: { key: ' ' } })],
  ['short key', Response.json({ data: { key: fetchedKey.slice(1) } })],
  ['invalid character in 26-character key', Response.json({ data: { key: `l${fetchedKey.slice(1)}` } })],
  ['key with trailing newline', Response.json({ data: { key: `${fetchedKey}\n` } })],
  ['non-string key', Response.json({ data: { key: 42 } })]
]) {
  test(`URL batch retains input on ${name}`, async t => {
    const url = 'https://e.test/a'
    const { view, post, events } = await urlBatch(t, [url])
    post.resolve(response)
    await view.handleURLs()
    assert.equal(view.urlInput.value, url)
    assert.equal(view.queue.value[0].status, 'error')
    assert.deepEqual(events, [])
  })
}

test('URL batch keeps failed and unprocessed links in order', async t => {
  const urls = Array.from({ length: 12 }, (_, i) => `https://e.test/${i}`)
  const { view, posts, post } = await urlBatch(t, urls)
  post.resolve(Response.json({ data: fetchedImage }))
  const fetch = globalThis.fetch
  t.mock.method(globalThis, 'fetch', async (path, opts) => {
    const result = await fetch(path, opts)
    return opts.body && JSON.parse(opts.body).url === urls[1] ? Response.json({}, { status: 400 }) : result
  })
  await view.handleURLs()
  assert.equal(posts().length, 10)
  assert.equal(view.urlInput.value, [urls[1], ...urls.slice(10)].join('\n'))
})

for (const switchUser of [false, true]) {
  test(`URL batch preserves edits (switch user: ${switchUser})`, async t => {
    const { view, post, user, events } = await urlBatch(t, ['https://e.test/a'])
    const done = view.handleURLs()
    if (switchUser) user.value = { id: 8 }
    await flush()
    view.urlInput.value = 'https://e.test/edited'
    post.resolve(Response.json({ data: fetchedImage }))
    await done
    assert.equal(view.urlInput.value, 'https://e.test/edited')
    assert.deepEqual(events, switchUser ? [] : ['uploaded'])
  })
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
  assert.equal(request.headers['X-Upload-Owner'], 'guest')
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

test('the same intended owner is sent with every file in a batch', async t => {
  const upload = pendingUpload(t, () => ({ state: 'processing' }))
  const files = ['one.png', 'two.png'].map(name => new File(['image'], name, { type: 'image/png' }))
  await upload.render({ user: ref({ id: 42 }), files })
  upload.post.resolve({ ok: true, json: async () => ({ data: { id: 5 } }) })
  await upload.finished()
  assert.deepEqual(upload.requests.filter(r => r.method === 'POST').map(r => r.headers['X-Upload-Owner']), ['42', '42'])
})

for (const step of ['getRandomValues', 'AbortController']) {
  test(`upload sends one ordinary POST without status (${step})`, async t => {
    if (step === 'getRandomValues') {
      t.mock.method(crypto, step, () => { throw new Error('unavailable') })
    } else if (step === 'AbortController') {
      t.mock.method(globalThis, step, function () { throw new Error('unavailable') })
    }
    const upload = pendingUpload(t, () => { throw new Error('unexpected poll') })
    const view = await upload.render()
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

for (const [label, lifecycle] of [['before mount', { mounted: false }], ['after unmount', { unmounted: true }]]) {
  test(`upload does not dispatch ${label}`, async t => {
    const upload = pendingUpload(t, () => { throw new Error('unexpected poll') })
    const view = await upload.render(lifecycle)
    await upload.finished()
    assert.equal(upload.requests.length, 0)
    assert.equal(view.queue.value.length, 0)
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

for (const [change, nextUser] of [['logout', null], ['switch account', { id: 2 }], ['unmount', null]]) {
  test(`upload discards stale batch work on ${change}`, async t => {
    const { ref, nextTick } = await import('vue')
    const user = ref({ id: 1, default_strategy_id: 3 })
    const files = ['first.png', 'second.png'].map(name => new File(['fixture'], name, { type: 'image/png' }))
    const upload = pendingUpload(t, () => ({ state: 'receiving' }))
    const view = await upload.render({ user, files })
    assert.equal(upload.requests.length, 1)
    const initialPost = upload.requests[0]
    const pending = view.queue.value[0]
    view.opts.album_id = 9
    view.opts.visibility = 'private'
    if (change === 'unmount') upload.unmount()
    else user.value = nextUser
    await nextTick()
    // Model a completion that won the race against client cancellation.
    upload.post.resolve(Response.json({ data: { id: 42 } }))
    await upload.finished()
    assert.equal(upload.requests.length, 1, 'must not dispatch the remaining batch')
    assert.equal(initialPost.signal?.aborted, true, 'cancel a pending POST when possible')
    assert.equal(pending.result, null, 'drop the late result')
    assert.deepEqual(upload.events, [])
    assert.equal(view.queue.value.length, 0)
    assert.equal(view.opts.album_id, 0)
    assert.equal(view.opts.visibility, 'public')
    if (change !== 'unmount') assert.equal(view.opts.strategy_id, nextUser?.default_strategy_id ?? 0)
  })
}

test('an upload 401 invalidates the batch without sending any queued file as a guest', async t => {
  const { ref } = await import('vue')
  const user = ref({ id: 1 })
  const files = ['first.png', 'second.png'].map(name => new File(['fixture'], name, { type: 'image/png' }))
  const upload = pendingUpload(t, () => { throw new Error('unexpected poll') })
  const view = await upload.render({ user, files })
  upload.post.resolve(Response.json({ ok: false, message: '请先登录' }, { status: 401 }))
  await upload.finished()
  assert.equal(upload.requests.length, 1)
  assert.deepEqual(upload.events, ['session-invalid'])
  assert.equal(view.queue.value.length, 0)
})

for (const entry of ['select', 'drop', 'paste']) {
  test(`guest verification accepts at most one file via ${entry}`, async t => {
    if (entry === 'paste') {
      const previous = Object.getOwnPropertyDescriptor(globalThis, 'document')
      Object.defineProperty(globalThis, 'document', { configurable: true, value: { activeElement: null } })
      t.after(() => {
        if (previous) Object.defineProperty(globalThis, 'document', previous)
        else delete globalThis.document
      })
    }
    const files = ['first.png', 'second.png'].map(name => new File(['fixture'], name, { type: 'image/png' }))
    const upload = pendingUpload(t, () => { throw new Error('unexpected poll') })
    const view = await upload.render({ props: { captchaProvider: 'builtin', captchaOnGuestUpload: true }, startImmediately: false })
    view.opts.auto_copy = false
    view.guestCaptchaData.value = { captcha_id: 'fixture', captcha_code: 'F123', turnstile_token: '' }
    const submit = selected => {
      if (entry === 'select') return view.handleFiles(selected)
      if (entry === 'drop') return view.onDrop({ dataTransfer: { files: selected } })
      return view.onPaste({ preventDefault() {}, clipboardData: { items: selected.map(file => ({ type: file.type, getAsFile: () => file })) } })
    }
    submit(files)
    assert.equal(upload.requests.length, 0, 'reject a multi-image selection without consuming the challenge')
    submit(files.slice(0, 1))
    submit(files.slice(1))
    assert.equal(upload.requests.length, 1, 'do not submit another request while verification is in flight')
    assert.equal(upload.requests[0].body.get('captcha_id'), 'fixture')
    upload.post.resolve(Response.json({ data: { id: 42 } }))
    await flush()
    submit(files.slice(1))
    assert.equal(upload.requests.length, 1, 'a consumed challenge must not be reused')
  })
}

async function appState(t) {
  const { default: app } = await vite.ssrLoadModule('/src/App.vue')
  for (const [key, value] of Object.entries({ localStorage: { getItem: () => null }, document: {}, window: { location: { origin: 'http://fixture.test' } } })) {
    const prior = Object.getOwnPropertyDescriptor(globalThis, key)
    Object.defineProperty(globalThis, key, { configurable: true, value })
    t.after(() => prior ? Object.defineProperty(globalThis, key, prior) : delete globalThis[key])
  }
  let state
  await renderToString(createSSRApp({
    setup(props, context) {
      state = app.setup(props, context)
      return () => h('div')
    }
  }), {})
  return state
}

test('late bootstrap keeps preferences confirmed after it started', async t => {
  const state = await appState(t)
  const pending = Promise.withResolvers()
  const original = { id: 1, role: 'admin', default_strategy_id: 1, preferences: { default_format: 'markdown', auto_copy: true } }
  const updated = { ...original, default_strategy_id: 2, preferences: { default_format: 'url', auto_copy: false } }
  let boots = 0
  t.mock.method(globalThis, 'fetch', async (url) => {
    if (url === '/api/app/bootstrap') {
      const data = ++boots === 1 ? { initialized: true, user: original } : await pending.promise
      return Response.json({ data })
    }
    if (url === '/api/app/profile/preferences') return Response.json({ data: updated })
    assert.equal(url, '/api/app/stats')
    return Response.json({ data: {} })
  })
  await state.loadBootstrap()
  const background = state.loadBootstrap(false)
  await state.saveUploadPreferences({ default_strategy_id: 2, preferences: { default_format: 'url', auto_copy: false } })
  pending.resolve({ initialized: true, site_name: 'New site settings', user: { ...original, role: 'user', preferences: { ...original.preferences, tg_default_original: true } } })
  await background
  assert.equal(state.siteName.value, 'New site settings')
  assert.equal(state.user.value.role, 'user')
  assert.equal(state.user.value.default_strategy_id, 2)
  assert.deepEqual(state.user.value.preferences, { ...updated.preferences, tg_default_original: true })
})

test('an older bootstrap cannot replace a newer account snapshot', async t => {
  const state = await appState(t)
  const old = Promise.withResolvers()
  let boots = 0
  t.mock.method(globalThis, 'fetch', async (url) => {
    if (url !== '/api/app/bootstrap') return Response.json({ data: {} })
    return Response.json({ data: ++boots === 1 ? await old.promise : { initialized: true, user: { id: 2 } } })
  })
  const background = state.loadBootstrap(false)
  await state.loadBootstrap()
  old.resolve({ initialized: true, user: { id: 1 } })
  await background
  assert.equal(state.user.value.id, 2)
  assert.equal(state.bootLoading.value, false)
})

test('upload preferences apply a full save response and restore the saved value on failure', async t => {
  const { ref } = await import('vue')
  const user = ref({ id: 1, preferences: { default_format: 'markdown', auto_copy: true } })
  const upload = pendingUpload(t, () => { throw new Error('unexpected poll') })
  const saved = { id: 1, default_strategy_id: 4, preferences: { default_format: 'url', auto_copy: true, tg_default_original: false } }
  const writes = []
  const savePreferences = async body => {
    writes.push(body)
    if (writes.length > 1) throw new Error('fixture save failed')
    return saved
  }
  const view = await upload.render({ user, props: { savePreferences }, startImmediately: false })
  view.opts.copy_format = 'html'
  await view.savePref({ preferences: { default_format: 'html' } })
  assert.deepEqual(writes, [{ preferences: { default_format: 'html' } }])
  assert.equal(view.opts.copy_format, 'url', 'use the server-confirmed value')
  assert.equal(view.opts.strategy_id, 0, 'do not overwrite unrelated fields')
  view.opts.copy_format = 'bbcode'
  await view.savePref({ preferences: { default_format: 'bbcode' } })
  assert.equal(view.opts.copy_format, 'url', 'restore the last saved value')
  const { toastState } = await vite.ssrLoadModule('/src/api.js')
  assert.ok(toastState.items.some(item => item.type === 'error' && item.msg.includes('fixture save failed')))
})

test('guest upload cannot choose private visibility', async () => {
  const guest = await render('UploadView')
  const member = await render('UploadView', undefined, { user: { id: 8 } })
  assert.match(guest.html, /<button[^>]+disabled[^>]*>[\s\S]*?游客仅可上传公开图片/)
  assert.doesNotMatch(member.html, /游客仅可上传公开图片/)
})
