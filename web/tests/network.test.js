import test from 'node:test'
import assert from 'node:assert/strict'
import { publicOrigin } from '../src/origins.js'
import * as network from '../src/origins.js'
import { readFileSync } from 'node:fs'
import { parse } from 'vue/compiler-sfc'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'

// Exercise the actual SFC and its submit handler without a DOM or a live API.
const vite = await createServer({
  root: new URL('../', import.meta.url).pathname,
  configFile: false, plugins: [vue()],
  server: { middlewareMode: true, hmr: false, watch: null },
  optimizeDeps: { noDiscovery: true }
})
test.after(() => vite.close())
const { default: NetworkSettings } = await vite.ssrLoadModule('/src/components/NetworkSettings.vue')

const origins = { siteUrl: 'https://app.example.com', imageBaseUrl: 'https://img.example.com' }
async function renderForm(component, props, init) {
  let state
  const app = createSSRApp({
    ...component,
    async setup(props, context) {
      state = component.setup(props, context)
      if (init) await init(state)
      return state
    }
  }, props)
  const html = await renderToString(app, {})
  return { ...state, html }
}

async function networkForm(props = {}) {
  const saves = []
  const state = await renderForm(NetworkSettings, {
    active: true, ...origins, ...props, onSave: value => saves.push(value)
  })
  return { ...state, saves }
}

test('a previously saved image base stays off until the admin saves read-only mode', async () => {
  for (const imageDomainMode of [undefined, '', 'off']) {
    const { form, save, saves, html } = await networkForm({ imageDomainMode })
    save()
    assert.equal(saves[0].image_domain_mode, 'off')
    assert.equal(saves[0].image_base_url, origins.imageBaseUrl)
    assert.match(html, /name="image_domain_mode"/)
    assert.doesNotMatch(html, /name="image_domain_verified"/)
    form.imageMode = 'readonly'
    save()
    assert.equal(saves[1].image_domain_mode, 'readonly')
    assert.ok(!('image_domain_verified' in saves[1]))
  }
})

test('read-only requires distinct hosts and disallows mixed content', async () => {
  const { form, save, saves } = await networkForm()
  form.imageMode = 'readonly'
  for (const [site, image] of [
    ['', origins.imageBaseUrl], [origins.siteUrl, ''],
    ['http://app.example.com', 'https://APP.example.com:8443'],
    [origins.siteUrl, 'http://img.example.com'], [origins.siteUrl, 'https://img.example.com/path']
  ]) {
    Object.assign(form, { site, image })
    save()
    assert.equal(saves.length, 0, `${site} / ${image}`)
  }
  Object.assign(form, { site: 'http://app.example.com', image: 'http://IMG.example.com:8080/' })
  save()
  assert.equal(saves[0].image_base_url, 'http://img.example.com:8080')
})

test('activation requires a saved read-only entry and explicit verification', async () => {
  const initial = await networkForm()
  initial.form.imageMode = 'active'
  initial.save()
  assert.equal(initial.saves.length, 0)

  const { form, save, saves, html } = await networkForm({ imageDomainMode: 'readonly' })
  assert.match(html, /name="image_domain_verified"/)
  form.imageMode = 'active'
  save()
  assert.equal(saves.length, 0)
  form.verified = true
  save()
  assert.deepEqual(saves, [{
    proxy: { mode: 'direct', trusted: '', header: '' },
    site_url: origins.siteUrl, image_base_url: origins.imageBaseUrl,
    image_domain_mode: 'active', image_domain_verified: true
  }])
})

test('published origins stay locked; rollback keeps historical links in read-only mode', async () => {
  for (const imageDomainMode of ['readonly', 'active']) {
    const { form, save, saves, html } = await networkForm({ imageDomainMode })
    for (const change of [{ imageMode: 'off' }, { imageMode: 'unknown' },
      { site: 'https://other.example.com' }, { image: 'https://img.example.com:8443' }]) {
      Object.assign(form, { site: origins.siteUrl, image: origins.imageBaseUrl, imageMode: 'active', verified: true }, change)
      save()
      assert.equal(saves.length, 0, JSON.stringify(change))
    }
    Object.assign(form, { image: origins.imageBaseUrl, imageMode: imageDomainMode, verified: false })
    save()
    assert.equal(saves[0].image_domain_mode, imageDomainMode)
    assert.ok(!('image_domain_verified' in saves[0]))
    form.imageMode = 'readonly'
    save()
    assert.equal(saves[1].image_domain_mode, 'readonly')
    assert.ok(!('image_domain_verified' in saves[1]))
    assert.equal(html.match(/<input[^>]+name="(?:site_url|image_base_url)"[^>]*readonly/g)?.length, 2)
    assert.match(html, /历史链接/)
  }
})

test('domain settings explain link priority and keep proxy preview independent', async t => {
  const { form, diagnose, saves, html } = await networkForm({ imageDomainMode: 'readonly' })
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    requests.push([url, opts.method, JSON.parse(opts.body)])
    return Response.json({ data: { current: {}, preview: {} } })
  })
  Object.assign(form, { imageMode: 'active', verified: true })
  await diagnose('preview')
  assert.deepEqual(requests, [['/api/app/admin/proxy/preview', 'POST', { mode: 'direct', trusted: '', header: '' }]])
  assert.deepEqual(saves, [])
  assert.ok(/直链.*原图.*优先/.test(html))
  assert.ok(/私有.*授权分享.*主站/.test(html))
})

test('admin forwards saved mode, keeps the revision and isolates general saves', async t => {
  const { default: AdminView } = await vite.ssrLoadModule('/src/components/AdminView.vue')
  const settings = {
    proxy: { mode: 'direct', trusted: '', header: '' }, site_url: origins.siteUrl,
    image_base_url: origins.imageBaseUrl, image_domain_mode: 'readonly'
  }
  const puts = []
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    if (opts.method === 'PUT') puts.push(JSON.parse(opts.body))
    return Response.json({ data: { settings, network_revision: `r${puts.length}` } })
  })
  const admin = await renderForm(AdminView, {}, async state => {
    state.subTab.value = 'network'
    await state.loadSettings()
  })
  assert.ok(admin.html.includes('name="image_domain_verified"'), 'saved read-only mode reaches the form')
  admin.cfg.site_name = 'unsaved'
  settings.image_domain_mode = 'active'
  await admin.saveSettings({ ...settings, image_domain_verified: true })
  assert.deepEqual(puts[0], { ...settings, image_domain_verified: true, network_revision: 'r0' })
  assert.equal(admin.cfg.image_domain_mode, 'active')
  assert.equal(admin.cfg.site_name, 'unsaved')
  admin.subTab.value = 'general'
  await admin.saveSettings()
  assert.equal(puts[1].site_name, 'unsaved')
  for (const key of [...Object.keys(settings), 'image_domain_verified']) assert.ok(!(key in puts[1]), key)
})

test('Cloudflare update time accepts RFC3339Nano', () => {
  assert.equal(network.updateSeconds('2026-12-18T01:02:03.123456789Z'), Date.parse('2026-12-18T01:02:03Z') / 1000)
  assert.equal(network.updateSeconds('bad'), 0)
})

test('read-only verification fields cannot submit network settings', () => {
  const source = readFileSync(new URL('../src/components/NetworkSettings.vue', import.meta.url), 'utf8')
  const { descriptor } = parse(source)
  const forms = descriptor.template.ast.children.filter(n => n.tag === 'form')
  assert.equal(forms.length, 1)
  assert.doesNotMatch(forms[0].loc.source, /gate\[|gate\./)
  assert.match(descriptor.template.content, /gate\[key\]/)
})

test('allow an empty base or HTTP(S) origin, retaining explicit ports', () => {
  assert.equal(publicOrigin(''), '')
  assert.equal(publicOrigin(' HTTPS://IMG.Example:443/ '), 'https://img.example:443')
  assert.equal(publicOrigin('http://[2001:db8::1]:8080/'), 'http://[2001:db8::1]:8080')
  assert.equal(publicOrigin('http://localhost'), 'http://localhost')
})

test('reject credentials, ambiguous hosts, paths and non-HTTP URLs', () => {
  for (const value of ['//host', 'file://host', 'https://user@host', 'https://host:0',
    'https://host:65536', 'https://a..b', 'https://127.1', 'https://host/path',
    'https://host/..', 'https://host?', 'https://host#part', 'https://host\n']) {
    assert.equal(publicOrigin(value), null, value)
  }
})
