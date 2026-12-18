import test from 'node:test'
import assert from 'node:assert/strict'
import { publicOrigin } from '../src/origins.js'
import * as network from '../src/origins.js'
import { readFileSync } from 'node:fs'
import { parse } from 'vue/compiler-sfc'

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
