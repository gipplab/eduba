const $ = (id) => document.getElementById(id)

const LIVE_TTL = 2 * 60 * 1000
const MOST_SHOWN = 12 // other copies drawn per file
const live = new Map() // Cid -> other copies found by "Check now", kept for LIVE_TTL
const folders = new Map() // Cid -> true for a folder, once the node has looked
const opened = new Set() // paths of the folders that are expanded
const listings = new Map() // path -> entries, or the error from reading them
let target = 5 // other copies a file should have, until the config is read
let gateway = ''
let files = []

async function api (cmd, params = {}) {
  const res = await fetch(`/api/v0/${cmd}?${new URLSearchParams(params)}`, { method: 'POST' })
  const text = await res.text()
  if (!res.ok) throw new Error(message(text) || res.statusText)
  return parse(text)
}

// Responses are one JSON value or one per line.
function parse (text) {
  try {
    return [JSON.parse(text)]
  } catch {
    return text.split('\n').filter(Boolean).map((line) => JSON.parse(line))
  }
}

function message (text) {
  try {
    return JSON.parse(text).Message
  } catch {
    return text
  }
}

// Sends files with their paths, so the node rebuilds the folders.
// fetch has no upload progress.
function upload (parts, onProgress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', '/api/v0/add?pin=false&fast-provide-root=false&progress=false')
    xhr.upload.onprogress = (e) => onProgress(e.loaded / e.total)
    xhr.onerror = () => reject(new Error('could not reach this device'))
    xhr.onload = () => {
      if (xhr.status !== 200) return reject(new Error(message(xhr.responseText) || xhr.statusText))
      resolve(parse(xhr.responseText))
    }
    const form = new FormData()
    // the node expects the files of a folder next to each other
    parts.sort((a, b) => (a.path < b.path ? -1 : 1))
    for (const part of parts) form.append('file', part.file, encodeURIComponent(part.path))
    xhr.send(form)
  })
}

function describe (file) {
  const always = file.LastResult === 'user-pin'
  const here = file.HasOnDemandPin || always
  // these results leave LastProviderCount untouched
  const stale = !file.LastResult || ['error', 'lookup-unknown', 'user-pin'].includes(file.LastResult)
  const others = live.get(file.Cid) ?? (stale ? undefined : file.LastProviderCount)

  // the note says only what the icons cannot show
  let note = ''
  if (always) note = 'always kept here'
  else if (others === undefined) note = file.FailureCount > 0 ? 'no answer yet' : 'checking'
  else if (!here && file.LastResult === 'storage-limit') note = 'no space left here'
  else if (!here && others > 0 && others < target) note = 'getting a copy'

  // the node lets go of its copy on that day, if the others still hold theirs
  const leaving = here && !always && file.UnpinAt ? day(file.UnpinAt) : ''

  return { name: file.Name || `File ${file.Cid.slice(-6)}`, here, leaving, others, note }
}

function day (iso) {
  return new Date(iso).toLocaleDateString(undefined, { day: 'numeric', month: 'long' })
}

function size (n) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000
    i++
  }
  return `${n < 10 && i > 0 ? n.toFixed(1) : Math.round(n)} ${units[i]}`
}

function el (tag, className, text) {
  const node = document.createElement(tag)
  if (className) node.className = className
  if (text !== undefined) node.textContent = text
  return node
}

const ICONS = {
  file: 'M4 2.5h5l3 3v8h-8zM9 2.5v3h3',
  folder: 'M2.5 4h4l1.5 1.5h5.5v7h-11z',
  open: 'M6.5 3.5h-3v9h9v-3M9.5 2.5h4v4M13.5 2.5l-6 6',
  link: 'M6.5 9.5l3-3M7.5 4.5l1-1a2.5 2.5 0 0 1 3.5 3.5l-1 1M8.5 11.5l-1 1a2.5 2.5 0 0 1-3.5-3.5l1-1',
  remove: 'M4 4l8 8M12 4l-8 8',
  done: 'M3 8.5l3.5 3.5 6.5-7',
  refresh: 'M14.7 3.3v3.6h-3.6M13.2 9.9a5.4 5.4 0 1 1-1.27-5.62l2.77 2.62'
}

function icon (name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  const path = document.createElementNS(svg.namespaceURI, 'path')
  svg.setAttribute('viewBox', '0 0 16 16')
  path.setAttribute('d', ICONS[name])
  svg.append(path)
  return svg
}

function action (tag, name, label) {
  const node = el(tag)
  if (tag === 'button') node.type = 'button'
  node.title = label
  node.ariaLabel = label
  node.append(icon(name))
  return node
}

function openLink (path, name) {
  const open = action('a', 'open', 'Open')
  const encoded = path.split('/').map(encodeURIComponent).join('/')
  open.href = `${gateway}${encoded}?filename=${encodeURIComponent(name)}`
  open.target = '_blank'
  open.rel = 'noopener'
  return open
}

function copies (view) {
  const row = el('span', 'copies')
  row.role = 'img'
  if (view.others === undefined) row.ariaLabel = 'not counted yet'
  else row.ariaLabel = `${view.others} other ${view.others === 1 ? 'copy' : 'copies'}, ${view.here ? 'one' : 'none'} on this device`

  if (view.leaving) {
    row.ariaLabel += `, released on ${view.leaving}`
    row.title = `This device releases its copy on ${view.leaving}`
  }

  // the first place belongs to this device and stays empty without a copy here
  row.append(el('i', `copy here${view.here ? ' on' : ''}${view.leaving ? ' leaving' : ''}`))
  const others = Math.min(view.others ?? 0, MOST_SHOWN)
  for (let i = 0; i < others; i++) row.append(el('i', 'copy on'))
  if (view.others !== undefined) {
    for (let i = others; i < target; i++) row.append(el('i', 'copy need'))
  }
  return row
}

// folder is the path to expand, empty for a file
function nameCell (name, folder, depth) {
  const td = el('td', 'name')
  td.style.setProperty('--depth', depth)
  if (!folder) {
    td.append(icon('file'), name)
    return td
  }
  const button = el('button')
  button.type = 'button'
  button.ariaExpanded = opened.has(folder)
  button.onclick = () => toggle(folder)
  button.append(icon('folder'), name)
  td.append(button)
  return td
}

function row (file) {
  const view = describe(file)
  const path = `/ipfs/${file.Cid}`
  const folder = folders.get(file.Cid)
  const tr = el('tr')

  const count = el('td')
  count.append(copies(view))

  const actions = el('td', 'actions')
  if (gateway && !folder) actions.append(openLink(path, view.name))
  const copy = action('button', 'link', 'Copy link')
  copy.onclick = async () => {
    await navigator.clipboard.writeText(`ipfs://${file.Cid}?filename=${encodeURIComponent(view.name)}`)
    copy.replaceChildren(icon('done'))
    setTimeout(() => copy.replaceChildren(icon('link')), 1500)
  }
  const remove = action('button', 'remove', 'Remove')
  remove.onclick = () => confirmRemove(file, view)
  actions.append(copy, remove)

  tr.append(nameCell(view.name, folder && path, 0), count, el('td', 'note', view.note), actions)
  return folder && opened.has(path) ? [tr, ...inside(path, 1)] : [tr]
}

function inside (path, depth) {
  const listing = listings.get(path)
  if (!Array.isArray(listing)) {
    const tr = el('tr', 'inside')
    const td = el('td', 'note', listing ? 'could not open this folder' : 'opening...')
    td.colSpan = 4
    td.style.setProperty('--depth', depth)
    tr.append(td)
    return [tr]
  }

  const rows = []
  for (const entry of listing) {
    const child = `${path}/${entry.Name}`
    const folder = entry.Type === 1
    const tr = el('tr', 'inside')
    const actions = el('td', 'actions')
    if (gateway && !folder) actions.append(openLink(child, entry.Name))
    tr.append(nameCell(entry.Name, folder && child, depth), el('td'), el('td', 'note', folder ? '' : size(entry.Size)), actions)
    rows.push(tr)
    if (folder && opened.has(child)) rows.push(...inside(child, depth + 1))
  }
  return rows
}

async function toggle (path) {
  if (opened.delete(path)) {
    // a folder that could not be read is read again when it is opened next
    if (!Array.isArray(listings.get(path))) listings.delete(path)
    return draw()
  }
  opened.add(path)
  draw()
  if (listings.has(path)) return
  try {
    const [res] = await api('ls', { arg: path, timeout: '30s' })
    listings.set(path, res.Objects[0].Links)
  } catch (error) {
    listings.set(path, error)
  }
  draw()
}

// A registration does not say if it is a file or a folder, the node has to look.
let looking = false
async function findFolders () {
  if (looking) return
  looking = true
  for (const file of files) {
    if (folders.has(file.Cid)) continue
    try {
      const [stat] = await api('files/stat', { arg: `/ipfs/${file.Cid}`, timeout: '10s' })
      folders.set(file.Cid, stat.Type === 'directory')
    } catch {
      folders.set(file.Cid, false) // out of reach, shown as a file
    }
    draw()
  }
  looking = false
}

function draw () {
  $('files').replaceChildren(...files.flatMap(row))
  $('list').hidden = files.length === 0
  $('empty').hidden = files.length > 0
}

function banner (text) {
  $('banner').textContent = text
  $('banner').hidden = !text
}

function job (name) {
  const item = el('li')
  const status = el('span', '', 'adding')
  const bar = el('progress')
  bar.max = 1
  bar.value = 0
  item.append(el('b', '', name), status, bar)
  $('jobs').append(item)
  return {
    progress (fraction) { bar.value = fraction },
    done () { item.remove() },
    fail (error) {
      status.textContent = explain(error)
      bar.remove()
      const close = el('button', '', 'Dismiss')
      close.type = 'button'
      close.onclick = () => item.remove()
      item.append(close)
    }
  }
}

function explain (error) {
  if (error.message.includes('already registered')) return 'already in your files'
  if (error.message.includes('not enabled')) return 'replication is switched off on this device'
  return error.message
}

// An item becomes one entry of the list: a file, or a folder with all its parts.
async function addItems (items) {
  for (const item of items) {
    const j = job(item.name)
    try {
      if (item.parts.length === 0) throw new Error('this folder is empty')
      const added = await upload(item.parts, j.progress)
      const root = added.find((entry) => entry.Name === item.name)
      folders.set(root.Hash, item.parts[0].path !== item.name)
      await api('pin/ondemand/add', { arg: root.Hash, name: item.name })
      j.done()
    } catch (error) {
      j.fail(error)
    }
    await refresh()
  }
}

function hidden (name) {
  return name.startsWith('.')
}

// Reads a dropped file or folder. Hidden files inside a folder are left out, as "ipfs add" does.
async function readEntry (entry) {
  if (entry.isFile) {
    const file = await new Promise((resolve, reject) => entry.file(resolve, reject))
    return [{ path: entry.fullPath.slice(1), file }]
  }
  const parts = []
  const reader = entry.createReader()
  for (;;) {
    const batch = await new Promise((resolve, reject) => reader.readEntries(resolve, reject))
    if (batch.length === 0) return parts
    for (const child of batch) {
      if (!hidden(child.name)) parts.push(...await readEntry(child))
    }
  }
}

// Accepts ipfs://CID, /ipfs/CID, a gateway URL or a bare CID.
function parseLink (text) {
  const input = text.trim()
  let path = ''
  let name = ''
  try {
    const url = new URL(input)
    name = url.searchParams.get('filename') || ''
    const subdomain = url.hostname.match(/^([a-z0-9]+)\.ipfs\./i)
    if (url.protocol === 'ipfs:') path = `/ipfs/${url.host}${url.pathname}`
    else if (url.pathname.startsWith('/ipfs/')) path = url.pathname
    else if (subdomain) path = `/ipfs/${subdomain[1]}${url.pathname}`
  } catch {
    if (/^\/ipfs\/\S+$/.test(input)) path = input
    else if (/^[A-Za-z0-9]{40,}$/.test(input)) path = `/ipfs/${input}`
  }
  if (!path) return null
  path = decodeURI(path).replace(/\/+$/, '')
  const parts = path.split('/')
  if (!name && parts.length > 3) name = parts[parts.length - 1]
  return { path, name }
}

async function addLink (link) {
  const j = job(link.name || 'Shared')
  try {
    const params = { arg: link.path }
    if (link.name) params.name = link.name
    await api('pin/ondemand/add', params)
    j.done()
  } catch (error) {
    j.fail(error)
  }
  await refresh()
}

function confirmRemove (file, view) {
  const dialog = $('confirm')
  $('confirm-text').textContent = view.here
    ? `Remove "${view.name}"? This device deletes its copy.`
    : `Remove "${view.name}" from your files?`
  dialog.onclose = async () => {
    if (dialog.returnValue !== 'ok') return
    try {
      await api('pin/ondemand/rm', { arg: file.Cid })
    } catch (error) {
      banner(explain(error))
    }
    await refresh()
  }
  dialog.showModal()
}

let expiry // the timer that drops the live counts
async function checkNow () {
  const button = $('check')
  button.disabled = true
  try {
    for (const file of await api('pin/ondemand/ls', { live: true })) {
      if (!file.ProvidersUnknown) live.set(file.Cid, file.Providers)
    }
    clearTimeout(expiry)
    expiry = setTimeout(() => {
      live.clear()
      draw()
    }, LIVE_TTL)
    banner('')
    draw()
  } catch (error) {
    banner(explain(error))
  }
  button.disabled = false
}

// Runs every few seconds. An unchanged list is not drawn again, which would lose the focus.
let listed = ''
async function refresh () {
  let answer
  try {
    answer = await api('pin/ondemand/ls')
  } catch {
    return // nodeStatus reports a node that is down
  }
  const text = JSON.stringify(answer)
  if (text !== listed) {
    listed = text
    files = answer.sort((a, b) => b.CreatedAt.localeCompare(a.CreatedAt))
    draw()
  }
  findFolders()
}

async function loadConfig () {
  const [config] = await api('config/show')
  target = config.OnDemandPinning?.ReplicationTargetMin ?? target

  const address = [].concat(config.Addresses?.Gateway || [])[0] || ''
  const match = address.match(/^\/ip[46]\/([^/]+)\/tcp\/(\d+)/)
  if (match && match[2] !== '0') {
    const host = match[1].includes(':') ? `[${match[1]}]` : match[1].replace('0.0.0.0', '127.0.0.1')
    gateway = `http://${host}:${match[2]}`
  }

  if (!config.Experimental?.OnDemandPinningEnabled) {
    banner('This node is not set up for Eduba. Apply the "eduba" profile and restart it.')
  }
}

// Peers, and whether others can reach this device.
async function nodeStatus () {
  const node = $('node')
  try {
    const [[swarm], [nat], [id]] = await Promise.all([api('swarm/peers'), api('swarm/addrs/autonat'), api('id')])
    const peers = swarm.Peers?.length || 0
    node.className = peers > 0 ? '' : 'down'
    if (peers === 0) {
      node.textContent = 'no connection'
      return
    }

    let reach = 'reachability unknown'
    if (nat.reachability === 'Public') {
      reach = 'directly reachable'
    } else if (nat.reachability === 'Private') {
      const kind = { cgnat: 'carrier NAT', 'double-nat': 'double NAT' }[nat.nat] || 'NAT'
      // a node that found a relay announces an address through it
      const relay = (id.Addresses || []).some((addr) => addr.includes('/p2p-circuit'))
      reach = `behind ${kind}, ${relay ? 'relay and hole punching' : 'not reachable'}`
    }
    node.textContent = `${peers} ${peers === 1 ? 'peer' : 'peers'} · ${reach}`
  } catch {
    node.className = 'down'
    node.textContent = 'not running'
  }
}

async function storage () {
  try {
    const [repo] = await api('repo/stat', { 'size-only': true })
    $('storage').textContent = `${size(repo.RepoSize)} of ${size(repo.StorageMax)} used on this device`
    $('storage').hidden = false
  } catch {
    $('storage').hidden = true
  }
}

function every (ms, fn) {
  fn()
  setInterval(() => { if (!document.hidden) fn() }, ms)
}

const adding = $('add-dialog')
$('choose').prepend(icon('file'))
$('choose-folder').prepend(icon('folder'))
$('add-link').prepend(icon('link'))

$('add').onclick = () => adding.showModal()
// a click on the backdrop lands on the dialog itself
adding.onclick = (e) => { if (e.target === adding) adding.close() }

$('choose').onclick = () => {
  adding.close()
  $('picker').click()
}
$('picker').onchange = (e) => {
  addItems([...e.target.files].map((file) => ({ name: file.name, parts: [{ path: file.name, file }] })))
  e.target.value = ''
}

$('choose-folder').onclick = () => {
  adding.close()
  $('folder-picker').click()
}
$('folder-picker').onchange = (e) => {
  const parts = [...e.target.files]
    .map((file) => ({ path: file.webkitRelativePath, file }))
    .filter((part) => !part.path.split('/').slice(1).some(hidden))
  if (parts.length > 0) addItems([{ name: parts[0].path.split('/')[0], parts }])
  e.target.value = ''
}

$('link').oninput = () => $('link').setCustomValidity('')
$('add-link').onsubmit = (e) => {
  e.preventDefault()
  const link = parseLink($('link').value)
  if (!link) {
    $('link').setCustomValidity('This is not a link to a shared file or folder.')
    $('link').reportValidity()
    return
  }
  adding.close()
  $('link').value = ''
  addLink(link)
}

$('check').append(icon('refresh'))
$('check').onclick = checkNow

// dragenter and dragleave fire for every element the pointer crosses
let entered = 0
window.addEventListener('dragenter', (e) => {
  e.preventDefault()
  entered++
  document.body.classList.add('dropping')
})
window.addEventListener('dragleave', () => {
  if (--entered === 0) document.body.classList.remove('dropping')
})
window.addEventListener('dragover', (e) => e.preventDefault())
window.addEventListener('drop', async (e) => {
  e.preventDefault()
  entered = 0
  document.body.classList.remove('dropping')
  // the entries are only readable while the event is handled
  const entries = [...e.dataTransfer.items].map((item) => item.webkitGetAsEntry()).filter(Boolean)
  const items = []
  for (const entry of entries) items.push({ name: entry.name, parts: await readEntry(entry) })
  addItems(items)
})

loadConfig().catch(() => {}).finally(() => {
  every(4000, refresh)
  every(15000, nodeStatus)
  every(60000, storage)
})
