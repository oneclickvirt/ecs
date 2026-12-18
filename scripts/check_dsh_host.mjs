import assert from 'node:assert/strict'
import path from 'node:path'
import os from 'node:os'
import { mkdtemp, rm } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { pathToFileURL } from 'node:url'
import * as Plugin from '../agent/dsh-plugin.mjs'
const root = process.argv[2]
if (!root) throw new Error('Pass an isolated DSH runtime directory containing node_modules')
const require = createRequire(path.join(path.resolve(root), 'package.json'))
const load = name => import(pathToFileURL(require.resolve(name)))
const available = name => {
  try { require.resolve(name); return true } catch (error) {
    if (error.code !== 'MODULE_NOT_FOUND') throw error
    return false
  }
}
// DSH 0.2.1 handles single calls directly in dsh-tools.
const registry = ['@deepseek-ai/dsh-tool-registry-native', '@deepseek-ai/dsh-tool-executor-native'].find(available)
const [{ Context }, prompt, tools, { evaluatePluginCompatibility }] = await Promise.all([
  '@deepseek-ai/cordis', '@deepseek-ai/dsh-system-prompt', '@deepseek-ai/dsh-tools', '@deepseek-ai/dsh-app-boot',
].map(load))
const manifest = createRequire(import.meta.url)('../package.json')
assert.equal(evaluatePluginCompatibility(manifest), undefined)
assert.equal(evaluatePluginCompatibility(manifest, {}, '0.2.1-rc.2')?.exempted, false)
assert.equal(evaluatePluginCompatibility(manifest, {}, '1.0.0-rc.1'), undefined)
const directory = await mkdtemp(path.join(os.tmpdir(), 'goecs-real-dsh-')), ctx = new Context()
try {
  if (available('@deepseek-ai/dsh-session-data-persisted')) await ctx.plugin((await load('@deepseek-ai/dsh-session-data-persisted')).default)
  if (registry === '@deepseek-ai/dsh-tool-registry-native') await ctx.plugin((await load('@deepseek-ai/dsh-session-projection')).default)
  await ctx.plugin(prompt.default)
  await ctx.plugin(tools.default)
  if (registry) await ctx.plugin(await load(registry))
  await ctx.plugin(Plugin, { stateDir: directory })
  const schemas = typeof ctx.tools.schemas === 'function' ? ctx.tools.schemas() : ctx.tools.getAll()
  assert.deepEqual(schemas.map(s => s.name).sort(), ['goecs_info', 'goecs_run', 'goecs_task'])
  const call = async action => {
    const id = 'goecs-test-' + action, name = 'goecs_info', signal = new AbortController().signal
    if (!registry) return ctx.tools.execute({ callId: id, name, arguments: { action }, signal })
    const { results } = await ctx.tools.execute({ calls: [{ type: 'tool-call', id, name, arguments: JSON.stringify({ action }) }], signal })
    return results[0].result
  }
  const result = await call('status')
  assert.equal(result.isError, false)
  assert.equal(result.value.uiOptional, true)
  assert.equal(result.value.host.tools, true)
  assert.equal(result.value.host.connection, false)
  assert.equal(result.value.tasks.length, 0)
  assert.equal(ctx.get('connection'), undefined)
  assert.equal((await call('invalid')).isError, true)
  console.log(JSON.stringify({ runtime: require('@deepseek-ai/dsh-tools/package.json').version, nativeTools: schemas.length, noWebRequired: true, validation: 'passed' }))
} finally {
  await ctx.fiber.dispose()
  await rm(directory, { recursive: true, force: true })
}
