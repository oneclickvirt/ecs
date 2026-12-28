import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import vm from 'node:vm'
import React, { act } from 'react'
import { JSDOM } from 'jsdom'
import { parseHelp, MENU } from './dsh-options.mjs'
import { parseReport, exportReport, liveText } from './dsh-report.mjs'

const pause = ms => new Promise(resolve => setTimeout(resolve, ms))
test('live terminal, finalized Pastebin reports, manual modes and navigation retention', { timeout: 20000 }, async t => {
  const dom = new JSDOM('<div id="root"></div>', { url: 'http://localhost/', runScripts: 'outside-only' }), { window } = dom
  const oldWindow = globalThis.window, oldDocument = globalThis.document
  globalThis.window = window; globalThis.document = window.document; globalThis.IS_REACT_ACT_ENVIRONMENT = true
  const { createRoot } = await import('react-dom/client')
  const h = React.createElement, slots = new Map(), cleanups = [], openedBundles = []
  let plugin, dictionaries, selected = true, task, submitted, enginePath = '', preparationCalls = 0, historyRemark = '', historyDeleted = false
  const actions = []
  const share = 'https://paste.spiritlhl.net/#/show/known-report'
  const settings = { showSidebar: true, requestAdmin: true, networkMode: 'direct', binaryPath: '', maxTaskSeconds: 3600 }
  const flags = parseHelp('  -menu\n    Menu\n  -json string\n    JSON\n  -cpu-method string\n    CPU method (default "sysbench")\n  -nt3-location string\n    Location (default "GZ")\n  -upload\n    Upload (default true)\n  -privacy\n    Private mode\n')
  window.ResizeObserver = class { observe() {} disconnect() {} }
  window.HTMLElement.prototype.getBoundingClientRect = () => ({ top: 40, left: 220, width: 1000, height: 850 })
  window.__ModuleLoader__ = { load: module => { plugin = module.factory(() => React) } }
  window.fetch = async (url, init) => {
    if (String(url).startsWith('https://registry.npmjs.org/')) return Response.json({ name: 'dsh-plugin-goecs', version: '0.2.49' })
    const input = JSON.parse(init.body); actions.push(input.action); let data
    if (input.action === 'status') data = { settings: { ...settings, binaryPath: enginePath }, targets: [{ id: 'local' }], tasks: task ? [task] : [], menus: MENU }
    else if (input.action === 'prepare') { preparationCalls++; if (preparationCalls === 1) return Response.json({ error: { code: 'DOWNLOAD_FAILED', message: 'Simulated ECONNRESET' } }, { status: 400 }); enginePath = '/verified/goecs'; data = { binaryPath: enginePath, flags } }
    else if (input.action === 'start') { submitted = input.test; data = { decision: { token: 'test-plan', needsAdmin: true, canElevate: true, needsFirewall: true, needsProxy: false, facts: { proxies: [] } } } }
    else if (input.action === 'continue') { assert.equal(input.decisions.privilege, 'elevate'); assert.equal(input.decisions.networkMode, 'direct'); task = { id: 'live-task-' + actions.filter(action => action === 'continue').length, choice: submitted.choice, status: 'running', startedAt: new Date().toISOString(), raw: '\x1b[?1049h请选择测试方案:\n1. 融合怪完全体\n' + '\n'.repeat(40) + '\x1b[?1049l----VPS融合怪测试----\n----系统基础信息----\nCPU: example\n' }; data = { task } }
    else if (input.action === 'task') data = { ...task, raw: undefined, output: input.offset === task.raw.length ? '' : liveText(task.raw), nextOffset: task.raw.length, length: task.raw.length, reportReady: ['completed', 'cancelled'].includes(task.status) }
    else if (input.action === 'report') { const document = parseReport(task.raw, { status: task.status }); data = { document: input.format === 'json' ? document : undefined, content: exportReport(document, input.format) } }
    else if (input.action === 'history') data = task && !historyDeleted ? [{ id: task.id, target: 'local', choice: task.choice, status: task.status, startedAt: task.startedAt, finishedAt: task.finishedAt, remark: historyRemark, shareURLs: [share] }] : []
    else if (input.action === 'updateHistory') { historyRemark = input.remark; data = { id: input.id, remark: historyRemark } }
    else if (input.action === 'deleteHistory') { historyDeleted = true; data = { removed: input.ids } }
    else throw new Error('Unexpected action ' + input.action)
    return Response.json({ data })
  }
  vm.runInContext(await readFile(new URL('./dsh-client.js', import.meta.url), 'utf8'), dom.getInternalVMContext())
  plugin.apply({ get: name => name === 'pluginNavigation' ? { openBundle: name => openedBundles.push(name) } : undefined, effect: fn => cleanups.push(fn()), locale: { register: (_key, value) => { dictionaries = value; return () => {} }, bind: () => key => dictionaries.zh[key] || key }, slots: { inject: (_slot, fn) => fn(), register: (options, component) => { slots.set(options.name, component); return () => {} } }, layout: { selectPanel: () => {} } })
  const root = createRoot(window.document.getElementById('root'))
  const render = () => { const Seat = slots.get('main'), Keeper = slots.get('shell.overlay'); root.render(h(React.Fragment, null, selected ? h(Seat) : h('div', null, 'Other DSH page'), h(Keeper, { t: key => dictionaries.zh[key] || key }))) }
  t.after(async () => { await act(async () => root.unmount()); for (const cleanup of cleanups) if (typeof cleanup === 'function') cleanup(); window.close(); globalThis.window = oldWindow; globalThis.document = oldDocument; delete globalThis.IS_REACT_ACT_ENVIRONMENT })
  const until = async predicate => { for (let i = 0; i < 100; i++) { await act(async () => { await pause(30) }); if (predicate()) return } assert.fail('UI condition did not become true') }
  const button = text => [...window.document.querySelectorAll('button')].find(node => node.textContent === text)
  const primaryStart = () => [...window.document.querySelectorAll('button.ge-primary')].find(node => node.textContent === '开始测试')
  const navButton = text => [...window.document.querySelectorAll('.ge-nav button')].find(node => node.textContent === text)
  await act(async () => render())
  await until(() => button('重试准备本体'))
  await until(() => window.document.querySelector('[data-plugin-update]'))
  assert.match(window.document.querySelector('[data-plugin-update]').textContent, /0\.2\.48.*0\.2\.49/)
  await act(async () => button('在 DSH 插件管理器查看更新').click())
  assert.deepEqual(openedBundles, ['dsh-plugin-goecs'])
  assert.deepEqual([...window.document.querySelectorAll('.ge-nav button')].map(node => node.textContent), ['插件设置', '开始测试', '测试报告', '历史记录', '关于本项目'])
  await act(async () => navButton('插件设置').click())
  assert.ok([...window.document.querySelectorAll('.ge-card h2')].some(node => node.textContent === '插件设置'))
  await act(async () => navButton('关于本项目').click())
  assert.ok(window.document.querySelector('[data-goecs-about]'))
  assert.equal(window.document.querySelector('[data-goecs-about] a[href="https://github.com/oneclickvirt/ecs"]')?.textContent, 'GitHub 仓库')
  assert.equal(window.document.querySelector('[data-goecs-about] a[href="https://paste.spiritlhl.net/"]')?.textContent, 'Pastebin 测评报告')
  await act(async () => button('开始测试').click())
  assert.equal(primaryStart().disabled, true)
  assert.equal(submitted, undefined)
  await act(async () => button('重试准备本体').click())
  await until(() => window.document.querySelector('[data-goecs-option="cpu-method"]'))
  assert.ok(preparationCalls >= 1)
  assert.equal(window.document.querySelector('[data-goecs-binary]').textContent, enginePath)
  const cpu = window.document.querySelector('[data-goecs-option="cpu-method"]')
  assert.equal(cpu.getAttribute('aria-label'), 'CPU 测试方法 (-cpu-method)'); assert.equal(cpu.tagName, 'SELECT'); assert.ok([...cpu.options].some(item => item.value === 'winsat'))
  assert.equal(window.document.querySelector('details').open, false)
  assert.ok([...window.document.querySelectorAll('label')].find(node => node.textContent === '公开上传并生成分享链接').querySelector('input').checked)
  await act(async () => { cpu.value = 'winsat'; cpu.dispatchEvent(new window.Event('change', { bubbles: true })) })
  await act(async () => primaryStart().click())
  await until(() => button('使用 root／管理员权限并启用防火墙'))
  assert.ok(button('普通权限继续测试'))
  assert.ok(window.document.querySelector('[role=dialog]').textContent.includes('Windows 防火墙'))
  await act(async () => button('使用 root／管理员权限并启用防火墙').click())
  await until(() => window.document.querySelector('.ge-terminal')?.textContent.includes('CPU: example'))
  assert.equal(submitted.choice, '1'); assert.equal(submitted.options['cpu-method'], 'winsat')
  assert.equal(task.status, 'running')
  assert.equal(window.document.querySelector('[data-goecs-final-report]'), null)
  assert.ok(!actions.includes('report'))
  const retained = window.document.querySelector('[data-goecs-panel]')
  await act(async () => { selected = false; render() })
  assert.equal(window.document.querySelector('[data-goecs-keeper]').hidden, true)
  task.raw += '----CPU测试----\n分数: 123\n'
  await until(() => window.document.querySelector('.ge-terminal')?.textContent.includes('CPU测试'))
  await act(async () => { selected = true; render() })
  assert.equal(window.document.querySelector('[data-goecs-panel]'), retained)
  assert.equal(window.document.querySelector('[data-goecs-final-report]'), null)
  assert.equal(task.status, 'running')
  await act(async () => button('开始测试').click())
  assert.equal(window.document.querySelector('[data-goecs-option="cpu-method"]').value, 'winsat')
  await act(async () => button('测试报告').click())
  task.raw += '分享: ' + share + '\n'
  task.status = 'completed'
  task.pastebinShareURL = share
  const final = () => window.document.querySelector('[data-goecs-final-report]')
  await until(() => final()?.querySelector('iframe'))
  assert.equal(final().querySelector('select').value, 'html')
  assert.equal(final().querySelector('iframe').getAttribute('src'), share + '?embed=goecs&lang=zh')
  assert.equal(final().querySelector('a').href, share + '?mode=report')
  const frame = final().querySelector('iframe')
  const origin = new URL(share).origin
  const send = (data, from = origin, source = frame.contentWindow) => act(async () => {
    window.dispatchEvent(new window.MessageEvent('message', { origin: from, source, data: { id: 'known-report', ...data } }))
  })
  const messages = []
  frame.contentWindow.postMessage = (data, to) => messages.push([data.fullscreen, to])
  await send({ type: 'goecs.pastebin.report', state: 'ready' })
  const expand = { type: 'goecs.pastebin.fullscreen', fullscreen: true }
  await send(expand, 'https://example.org')
  await send(expand, origin, window)
  await send({ ...expand, id: 'another-report' })
  assert.ok(!final().classList.contains('ge-expanded'))
  await send(expand)
  assert.ok(final().classList.contains('ge-expanded'))
  assert.equal(final().querySelector('iframe'), frame)
  await send({ type: 'goecs.pastebin.report', state: 'error' })
  assert.equal(window.getComputedStyle(frame).display, 'none')
  assert.ok(button('退出全屏'))
  await send({ type: 'goecs.pastebin.report', state: 'ready' })
  assert.equal(window.getComputedStyle(frame).display, 'block')
  await send({ ...expand, fullscreen: false })
  assert.deepEqual(messages, [[false, origin], [true, origin], [true, origin], [false, origin]])
  assert.ok(!actions.includes('report'))
  assert.ok(window.document.querySelector('.ge-terminal').textContent.includes('分数: 123'))
  assert.ok(window.document.querySelector('.ge-terminal').textContent.startsWith('----VPS融合怪测试----'))
  assert.ok(!window.document.querySelector('.ge-terminal').textContent.includes('请选择测试方案'))
  assert.ok(!window.document.querySelector('.ge-terminal').textContent.includes('\n\n\n'))
  await act(async () => button('开始测试').click())
  // A finished task must leave the next test's selectors usable.  In
  // particular, privacy is reversible from the public-upload switch even
  // when the previous test saved that advanced flag.
  assert.ok([...window.document.querySelectorAll('select')].every(node => !node.disabled))
  const upload = [...window.document.querySelectorAll('label')].find(node => node.textContent.includes('公开上传并生成分享链接')).querySelector('input')
  assert.equal(upload.disabled, false)
  await act(async () => window.document.querySelector('details summary').click())
  const privacy = window.document.querySelector('[data-goecs-option="privacy"]')
  await act(async () => { privacy.value = 'true'; privacy.dispatchEvent(new window.Event('change', { bubbles: true })) })
  assert.equal(upload.checked, false)
  await act(async () => upload.click())
  await until(() => privacy.value === '')
  assert.equal(upload.checked, true)
  const choices = [...window.document.querySelectorAll('.ge-choice')]
  await act(async () => choices.find(node => node.textContent.includes('并发')).click())
  assert.equal(choices.find(node => node.textContent.includes('并发')).getAttribute('aria-pressed'), 'true')
  await act(async () => button('测试报告').click())
  const viewMode = [...window.document.querySelectorAll('select')].at(-1)
  await act(async () => { viewMode.value = 'txt'; viewMode.dispatchEvent(new window.Event('change', { bubbles: true })) })
  await until(() => window.document.querySelector('.ge-report pre')?.textContent.startsWith('----VPS融合怪测试----'))
  assert.equal(final().querySelector('a').href, share)
  assert.ok(!window.document.querySelector('.ge-report pre').textContent.includes('请选择测试方案'))
  await act(async () => button('全屏展示').click())
  assert.ok(button('退出全屏'))
  await act(async () => window.dispatchEvent(new window.KeyboardEvent('keydown', { key: 'Escape' })))
  assert.ok(button('全屏展示'))
  // A slow Electron fullscreen transition must not reopen a cancelled reader.
  Object.defineProperty(window.document, 'fullscreenEnabled', { value: true })
  let owner = null
  Object.defineProperty(window.document, 'fullscreenElement', { get: () => owner })
  final().requestFullscreen = async () => {}
  window.document.exitFullscreen = async () => { owner = null }
  await act(async () => button('全屏展示').click())
  await act(async () => button('退出全屏').click())
  owner = final()
  await act(async () => window.document.dispatchEvent(new window.Event('fullscreenchange')))
  assert.equal(owner, null)
  assert.ok(button('全屏展示'))
  await act(async () => button('历史记录').click())
  await until(() => window.document.querySelector('.ge-history-item'))
  assert.ok(window.document.querySelector('.ge-history-item a[href="' + share + '"]'))
  const remark = window.document.querySelector('input[aria-label="备注"]')
  await act(async () => { remark.value = '本机回归'; remark.dispatchEvent(new window.Event('change', { bubbles: true })) })
  await act(async () => button('保存备注').click())
  await until(() => window.document.querySelector('.ge-toast')?.textContent === '已保存')
  await act(async () => button('删除').click())
  await until(() => !window.document.querySelector('.ge-history-item'))
  await act(async () => button('开始测试').click())
  const nextUpload = [...window.document.querySelectorAll('label')].find(node => node.textContent.includes('公开上传并生成分享链接')).querySelector('input')
  await act(async () => nextUpload.click())
  await act(async () => primaryStart().click())
  await until(() => button('使用 root／管理员权限并启用防火墙'))
  await act(async () => button('使用 root／管理员权限并启用防火墙').click())
  assert.equal(submitted.options.upload, false)
  await until(() => window.document.querySelector('.ge-terminal')?.textContent.includes('CPU: example'))
  assert.equal(final(), null)
  task.status = 'cancelled'
  await until(() => final()?.querySelector('pre')?.textContent.includes('CPU: example'))
  assert.equal(final().querySelector('select').value, 'txt')
  assert.equal(final().querySelector('option[value="html"]').disabled, true)
  assert.equal(final().querySelector('iframe'), null)
  assert.equal(final().querySelector('a'), null)
})
