import test from 'node:test'
import assert from 'node:assert/strict'
import { createSSRApp } from 'vue'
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

const { default: UploadView } = await vite.ssrLoadModule('/src/components/UploadView.vue')
const { default: AdminView } = await vite.ssrLoadModule('/src/components/AdminView.vue')

test('UploadView hides URL fetch tab when canUrlFetch is false and shows it when allowed', async () => {
  const guestHtml = await renderToString(createSSRApp(UploadView, {
    user: null, canUrlFetch: false, maxSizeMb: 5
  }))
  assert.doesNotMatch(guestHtml, /网络链接转存/)

  let state
  const userHtml = await renderToString(createSSRApp({
    ...UploadView,
    setup(props, ctx) {
      state = UploadView.setup(props, ctx)
      state.uploadMode.value = 'url'
      return state
    }
  }, { user: { id: 1, username: 'alice' }, canUrlFetch: true, maxSizeMb: 100 }))
  assert.match(userHtml, /本地文件上传/)
  assert.match(userHtml, /网络链接转存/)
  assert.match(userHtml, /通过网络链接转存图片/)
})

test('logout reloads guest permissions from bootstrap', async t => {
  const { default: App } = await vite.ssrLoadModule('/src/App.vue')
  for (const [key, value] of Object.entries({ localStorage: { getItem: () => null }, window: { location: { pathname: '/' } }, document: {} })) {
    const old = Object.getOwnPropertyDescriptor(globalThis, key)
    Object.defineProperty(globalThis, key, { configurable: true, value })
    t.after(() => old ? Object.defineProperty(globalThis, key, old) : delete globalThis[key])
  }
  const paths = []
  t.mock.method(globalThis, 'fetch', async path => {
    paths.push(path)
    return Response.json({ data: { user: null, can_url_fetch: true, allow_guest_upload: true } })
  })
  let state
  await renderToString(createSSRApp({ ...App, setup(props, ctx) {
    state = App.setup(props, ctx)
    state.user.value = { id: 1 }
    return state
  } }))
  await state.logout()
  assert.deepEqual(paths, ['/api/app/logout', '/api/app/bootstrap'])
  assert.equal(state.canUrlFetch.value, true)
  assert.equal(state.allowGuestUpload.value, true)
  assert.equal(state.user.value, null)
})

test('AdminView exposes all four url_fetch_policy options and saves the field', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (_path, options) => {
    requests.push(JSON.parse(options.body))
    return Response.json({ data: { settings: { url_fetch_policy: 'all' }, network_revision: 'r1' } })
  })
  let state
  const html = await renderToString(createSSRApp({
    ...AdminView,
    setup(props, ctx) {
      state = AdminView.setup(props, ctx)
      state.subTab.value = 'general'
      state.settingsReady.value = true
      return state
    }
  }))
  assert.match(html, /网络链接转存权限/)
  for (const label of ['关闭（禁止所有人通过链接转存）', '仅管理员可用', '全部登录用户可用', '所有用户（含游客']) {
    assert.ok(html.includes(label), `missing option: ${label}`)
  }
  state.cfg.url_fetch_policy = 'all'
  await state.saveSettings()
  assert.equal(requests.length, 1)
  assert.equal(requests[0].url_fetch_policy, 'all')
})
