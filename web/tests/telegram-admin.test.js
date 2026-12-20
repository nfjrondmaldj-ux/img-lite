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
const { default: AdminView } = await vite.ssrLoadModule('/src/components/AdminView.vue')

async function renderTelegram({ ready = true, enabled = true } = {}) {
  let state
  const app = createSSRApp({
    ...AdminView,
    setup(props, context) {
      state = AdminView.setup(props, context)
      state.subTab.value = 'telegram'
      state.settingsReady.value = ready
      Object.assign(state.cfg, { tg_admin_enabled: enabled, tg_admin_epoch: 'read-1', tg_admin_write_epoch: 'write-1' })
      return state
    }
  })
  const html = await renderToString(app)
  return { state, html }
}

test('the Telegram management page defaults to read-only and changes write policy with its own revision', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (path, options) => {
    const req = JSON.parse(options.body)
    requests.push({ path, method: options.method, body: req })
    const enabled = req.enabled ?? true
    return Response.json({ data: {
      enabled, revision: enabled ? 'read-1' : 'read-2',
      write_enabled: req.write_enabled ?? false, write_revision: `write-${requests.length + 1}`
    } })
  })
  const gated = await renderTelegram({ enabled: false })
  assert.doesNotMatch(gated.html, /开启普通账号写操作/)
  const { state, html } = await renderTelegram()
  assert.match(html, /当前为只读/)
  assert.match(html, /历史公开链接/)
  assert.match(html, /开启普通账号写操作/)
  assert.equal(state.cfg.tg_admin_write_enabled, false)
  await state.setTGAdminWriteEnabled(true)
  assert.equal(requests.length, 0, 'enabling requires explicit acknowledgement')
  state.tgAdminWriteAck.value = true
  await state.setTGAdminWriteEnabled(true)
  assert.deepEqual(requests[0], {
    path: '/api/app/admin/tg/policy', method: 'PUT', body: { write_enabled: true, revision: 'write-1' }
  })
  assert.equal(state.cfg.tg_admin_write_enabled, true)
  assert.equal(state.cfg.tg_admin_enabled, true)
  assert.equal(state.cfg.tg_admin_epoch, 'read-1')
  assert.equal(state.tgAdminWriteAck.value, false)
  await state.setTGAdminWriteEnabled(false)
  assert.deepEqual(requests[1].body, { write_enabled: false, revision: 'write-2' })
  await state.setTGAdminEnabled(false)
  assert.deepEqual(requests[2].body, { enabled: false, revision: 'read-1' })
  assert.equal(state.cfg.tg_admin_write_enabled, false)
  assert.equal(state.cfg.tg_admin_write_epoch, 'write-4')
})

test('only saving the Telegram tab sends explicit Bot changes with the loaded revision', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (_path, options) => {
    requests.push(JSON.parse(options.body))
    return Response.json({ data: { settings: {}, network_revision: 'network-r1' } })
  })
  const { state } = await renderTelegram()
  state.cfg.tg_bot_enabled = true
  state.cfg.tg_bot_token = 'offline-fixture'
  state.subTab.value = 'general'
  await state.saveSettings()
  for (const key of ['tg_bot_enabled', 'tg_bot_token', 'tg_bot_revision', 'tg_admin_enabled', 'tg_admin_epoch', 'tg_admin_write_enabled', 'tg_admin_write_epoch']) {
    assert.equal(Object.hasOwn(requests[0], key), false, `${key} must not be sent by general settings`)
  }
  state.subTab.value = 'telegram'
  await state.saveSettings()
  assert.equal(requests[1].tg_bot_enabled, true)
  assert.equal(requests[1].tg_bot_token, 'offline-fixture')
  assert.equal(requests[1].tg_bot_revision, 'read-1')
  assert.equal(Object.hasOwn(requests[1], 'site_name'), false, 'Telegram save does not resubmit unrelated drafts')
})

test('saving one tab preserves other drafts even on a full settings response', async t => {
  const { state } = await renderTelegram()
  const stored = { ...state.cfg, site_name: 'persisted name', ai_mod_prompt: 'persisted prompt', tg_bot_token: 'offline-old' }
  const requests = []
  t.mock.method(globalThis, 'fetch', async (_path, options) => {
    const sent = JSON.parse(options.body)
    requests.push(sent)
    Object.assign(stored, sent)
    return Response.json({ data: { settings: { ...stored }, network_revision: 'network-r1' } })
  })
  Object.assign(state.cfg, { site_name: 'name draft', ai_mod_prompt: 'prompt draft', tg_bot_token: 'offline-new' })
  await state.saveSettings()
  assert.equal(state.cfg.site_name, 'name draft')
  assert.equal(state.cfg.ai_mod_prompt, 'prompt draft')
  assert.equal(requests[0].tg_bot_token, 'offline-new')
  state.subTab.value = 'general'
  await state.saveSettings()
  assert.equal(Object.hasOwn(requests[1], 'ai_mod_prompt'), false, 'do not submit another tab draft')
  assert.equal(state.cfg.ai_mod_prompt, 'prompt draft')
  state.subTab.value = 'moderation'
  await state.saveSettings()
  assert.equal(requests[2].ai_mod_prompt, 'prompt draft')
  assert.equal(Object.hasOwn(requests[2], 'site_name'), false)
})

test('demotion edits the stored grant, not the effective admin privilege', async t => {
  const user = { id: 8, username: 'role', role: 'admin', status: 'active', quota_bytes: 1048576, allow_original: true, revision: '5' }
  const writes = []
  t.mock.method(globalThis, 'fetch', async (path, options) => {
    if (options.method === 'PUT') writes.push(JSON.parse(options.body))
    return Response.json({ data: [] })
  })
  const { state } = await renderTelegram()
  for (const [original, selected] of [[false, false], [false, true], [true, true], [true, false]]) {
    state.openEditUser({ ...user, original_granted: original })
    state.editUserForm.role = 'user'
    assert.equal(state.editUserForm.allow_original, original)
    state.editUserForm.allow_original = selected
    await state.saveEditUser()
    assert.deepEqual(writes.pop(), { revision: user.revision, role: 'user', allow_original: selected })
  }
  state.openEditUser({ ...user, role: 'user', allow_original: false, original_granted: false })
  state.editUserForm.allow_original = true
  state.editUserForm.role = 'admin'
  await state.saveEditUser()
  assert.deepEqual(writes.pop(), { revision: user.revision, role: 'admin' })
})

test('account edit sends only changed fields and discards a conflicting draft', async t => {
  const u = { id: 7, username: 'fixture', role: 'user', status: 'active', quota_bytes: 1572864, allow_original: true, revision: '9007199254740993' }
  const fresh = { ...u, status: 'disabled', quota_bytes: 12 * 1048576, revision: '9007199254740994' }
  const writes = []
  t.mock.method(globalThis, 'fetch', async (path, options) => {
    if (options.method === 'PUT') {
      writes.push({ path, body: JSON.parse(options.body) })
      if (writes.length === 1) return Response.json({ message: '账号已变更，请刷新后重试' }, { status: 409 })
    }
    return Response.json({ data: path === '/api/app/admin/users' ? [fresh] : [] })
  })
  const { state } = await renderTelegram()
  state.openEditUser(u)
  state.editUserForm.allow_original = false
  await state.saveEditUser()
  assert.deepEqual(writes, [{ path: '/api/app/admin/users/7', body: { revision: u.revision, allow_original: false } }])
  assert.equal(state.editUserModal.value, false)
  assert.equal(state.users.value[0].revision, fresh.revision)
  state.openEditUser(state.users.value[0])
  await state.saveEditUser()
  assert.equal(writes.length, 1, 'unchanged drafts do not write')
  state.openEditUser(state.users.value[0])
  state.editUserForm.quota_mb = 0
  await state.saveEditUser()
  assert.deepEqual(writes[1].body, { revision: fresh.revision, quota_mb: 0 })
})
