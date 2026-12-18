import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

for (const workflow of ['ci', 'release']) {
  test(`${workflow} runs all frontend tests before building`, () => {
    const yaml = readFileSync(new URL(`../../.github/workflows/${workflow}.yml`, import.meta.url), 'utf8')
    assert.match(yaml, /working-directory: web\s+run: \|\s+npm ci[^\n]*\n[ \t]+node --test tests\/\*\.test\.js\s+npm run build/)
  })
}
