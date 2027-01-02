import { api, limit, send, stream, upload } from './api.js'
import { $, el, icon, action, copier, copy, copyOnClick, redraw, dialogsClosed, openDialog, ask, askName } from './dom.js'
import { bonds, drawGraph } from './graph.js'
import { gatewayURL, isCollection, parseLink, shareLink } from './links.js'
import { changedMetadata, fillMetadata, remark } from './metadata.js'

const LIVE_TTL = 2 * 60 * 1000
const MORE_TTL = 60 * 60 * 1000
const MORE_AT_ONCE = 8 // lookups the node runs side by side
const SIZES = [10, 20, 50, 100] // entries a list can show at a time, the first unless another was chosen
const SIZE_KEY = 'per-page' // where the browser keeps that choice
const TAIL = 6 // characters of an ID that are enough to tell it from others
const INDEX_TTL = 2 * 60 * 1000
const ASK_TTL = 6 * 60 * 1000 // the node asks its collaborators every 5 minutes
const SEARCH_KEY = 'searched' // where the browser keeps when a page last searched for nodes
const AWAY_AFTER = 5 * 60 * 60 * 1000 // a node that runs renews its name every 4 hours
const NAME_TTL = 48 * 60 * 60 * 1000 // how long a name is valid without that
const MOST = 100 // nodes in the graph, which is slow and hard to read with more
const SOUGHT = 200 // nodes that a search ends with
const GOOGLE = 'generativelanguage.googleapis.com'
const OWN = 'own' // names the list of the own files, as a peer ID or a path names another
const RESULTS = 'results' // names the list of what the search finds beyond them
const INVITE = /^eduba1[a-z2-7]+$/i // an invite code, which a peer ID never looks like
const live = new Map() // Cid -> other copies found by "Check now", kept for LIVE_TTL
const more = new Map() // Cid -> other copies of a file that has just enough, counted for this page
const asked = new Map() // Cid -> when this page last asked for that count
const folders = new Map() // Cid -> true for a folder, once the node has looked
const opened = new Set() // places of the folders and nodes that are expanded
const listings = new Map() // path -> entries, or the error from reading them
const indexes = new Map() // OWN or a peer ID -> the single files and the metadata of that node, as readIndex left them
const shown = new Map() // list -> how many of its entries are drawn, once "Show more" added some
const nodes = new Map() // peer ID -> what that node publishes: its Name, Files and Index, when it was SeenAt and AskedAt
let peers = new Set() // peer IDs of the nodes that were added and not forgotten
let collaborators = new Set() // peer IDs of the nodes this one collaborates with
let trusted = new Set() // peer IDs of the collaborators whose taken files are replicated too
let blocked = new Set() // Cids that collaborations leave out
let collections = new Map() // Cid -> the live collection that it is the current version of
let unlisted = new Map() // Cid -> when this node lets go of a file that its node no longer lists
let self = '' // peer ID of this node
let alias = '' // the name this node gives itself
let invite = '' // the invite code of this node, empty without one
let target = 5 // other copies a file should have, until the config is read
let gateway = '' // where this browser reaches the gateway of the node, empty if it cannot
let shareGateway = '' // host of the public gateway for copied links
let step = SIZES.find((size) => size === Number(window.localStorage.getItem(SIZE_KEY))) ?? SIZES[0] // entries a list shows at a time
let metadata = new Map() // Cid -> the metadata it was given on this node
let mirrored = new Map() // Cid -> the metadata that came with a file from another node
let editing = '' // the Cid that the dialog for metadata is open for
let files = []
let kept = new Map() // Cid -> the own file with that Cid
let wanted = '' // what is searched for, in lower case
let entries // what catalog returns, until one of the lists behind it changes

// IDs start alike, their last characters tell them apart.
function tail (id) {
  return id.slice(-TAIL)
}

function title (file) {
  return file.Name || `File ${tail(file.Cid)}`
}

// What an entry goes by: the title it was given on this node or came with, or its name.
function displayName (cid, name) {
  return (metadata.get(cid) ?? mirrored.get(cid))?.Title || name
}

// The other copies the node knows of, if its last check got an answer.
function counted (file) {
  // these results leave the count untouched
  const stale = !file.LastResult || ['error', 'lookup-unknown', 'user-pin'].includes(file.LastResult)
  return stale ? undefined : file.KnownProviders
}

function describe (file) {
  const always = file.LastResult === 'user-pin'
  const here = file.HasOnDemandPin || always
  // the node stops counting at the target, the page may know of one more
  const stored = counted(file)
  const known = stored >= target ? Math.max(stored, more.get(file.Cid) ?? 0) : stored
  const others = live.get(file.Cid) ?? known

  // the note says what the icons cannot show, and is their tooltip
  let note = ''
  if (always) note = 'always kept here'
  else if (others === undefined) note = file.FailureCount > 0 ? 'no answer yet' : 'checking'
  else if (!here && file.LastResult === 'storage-limit') note = 'no space left here'
  else if (!here && others > 0 && others < target) note = 'getting a copy'

  // the node lets go of its copy on that day, if the others still hold theirs.
  // A file that its node no longer lists goes altogether, if it stays unlisted.
  const dropAt = unlisted.get(file.Cid)
  const releaseAt = here && !always ? file.UnpinAt : ''
  const leaving = dropAt || releaseAt ? day(dropAt || releaseAt) : ''

  const reason = followedIn(file) ? 'There is a newer version' : 'Its node no longer lists this file'

  return { name: title(file), here, leaving, unlisted: dropAt ? reason : '', others, note }
}

function day (iso) {
  return new Date(iso).toLocaleDateString(undefined, { day: 'numeric', month: 'long' })
}

function ago (time) {
  const hours = Math.floor((Date.now() - new Date(time)) / (60 * 60 * 1000))
  const text = new Intl.RelativeTimeFormat('en')
  return hours < 24 ? text.format(-hours, 'hour') : text.format(-Math.floor(hours / 24), 'day')
}

// What the entries of a node amount to: their files, or the entries themselves
// if the node does not say how many files they are, as older versions do.
function amount (listed) {
  const count = listed.reduce((sum, { Count = 0 }) => sum + Count, 0)
  return count > 0 || listed.length === 0 ? [count, 'file', 'files'] : [listed.length, 'entry', 'entries']
}

// The entries that a node has in full, which are those with a number. Without any
// number it is likely an older version, so all of them count.
function held (listed) {
  const full = listed.filter((file) => file.Count)
  return full.length > 0 ? full : listed
}

// What a node has, in words. A garbage collection may have taken the list of one
// that is away.
function holdings (id) {
  if (!nodes.has(id)) return 'not reached'
  const listed = nodes.get(id).Files
  return listed.length === 0 && away(id) ? '' : plural(...amount(listed))
}

function plural (n, one, many) {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`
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

// A file opens under its name, through the gateway of the node.
function openLink (path, name, text) {
  const open = el('a')
  const encoded = path.split('/').map(encodeURIComponent).join('/')
  open.href = `${gateway}${encoded}?filename=${encodeURIComponent(name)}`
  open.target = '_blank'
  open.rel = 'noopener'
  open.dataset.key = 'name'
  open.append(icon('file'), text)
  return open
}

// What every entry offers, a file or a folder, wherever it is listed.
function links (path, cid, name, ipns) {
  const actions = el('td', 'actions')
  const edit = action('edit', 'Metadata')
  edit.classList.toggle('quiet', !metadata.has(cid))
  edit.onclick = () => openMetadata(path, cid, name, ipns)
  actions.append(edit, ...copiers(path, cid, ipns))
  return actions
}

function copiers (path, cid, ipns = inFolder(path).length === 0 && collectionAt(path)?.Name) {
  const print = copier('cid', 'Copy fingerprint', () => print.value)
  print.value = ipns || cid
  print.title += ` ${print.value}`
  return [print, copier('link', 'Copy link', () => shareLink(shareGateway, ipns ? `/ipns/${ipns}` : linkPath(path)))]
}

// A live collection goes by its name, so that a link shows the version of the day.
function linkPath (path) {
  const live = collectionAt(path)
  return live ? ['/ipns', live.Name, ...inFolder(path)].join('/') : path
}

// The live collection of another node that this one has a file from.
function followedIn (file) {
  return file.From && [...collections.values()].find((live) => live.From === file.From)
}

// The live collection that a path leads into, and the names that follow its CID.
function collectionAt (path) {
  return collections.get(path.split('/')[2])
}

function inFolder (path) {
  return path.split('/').slice(3)
}

function copies (view) {
  const row = el('span', 'copies')
  row.role = 'img'
  // as many other copies are drawn as a file should have, a plus stands for more
  const others = Math.min(view.others ?? 0, target)
  const surplus = view.others > target
  if (view.others === undefined) row.ariaLabel = 'other copies unknown'
  else row.ariaLabel = `${surplus ? 'more than ' : ''}${others} other ${others === 1 ? 'copy' : 'copies'}, ${view.here ? 'one' : 'none'} on this device`

  if (view.leaving) {
    row.ariaLabel += `, ${view.unlisted ? 'removed' : 'released'} on ${view.leaving}`
    row.title = view.unlisted
      ? `${view.unlisted}. This device removes it on ${view.leaving}`
      : `This device releases its copy on ${view.leaving}`
  }
  if (view.note) {
    row.ariaLabel += `, ${view.note}`
    row.title ||= view.note
  }

  // the first place belongs to this device and stays empty without a copy here
  row.append(el('i', `copy here${view.here ? ' on' : ''}${view.leaving ? ' leaving' : ''}`))
  for (let i = 0; i < others; i++) row.append(el('i', 'copy on'))
  if (surplus) row.append(el('span', 'more', '+'))
  // the places that are left: needed, or unknown as long as nothing is counted
  const left = view.others === undefined ? 'copy unknown' : 'copy need'
  for (let i = others; i < target; i++) row.append(el('i', left))
  return row
}

// A row with nothing but a note, as wide as the list.
function noteRow (text, depth) {
  const tr = el('tr', depth ? 'inside wide' : 'wide')
  const td = el('td', 'note', text)
  td.style.setProperty('--depth', depth)
  tr.append(td)
  return tr
}

// A button in such a row, which looks like a link.
function textButton (key, label, onClick) {
  const button = el('button', '', label)
  button.type = 'button'
  button.dataset.key = key
  button.onclick = onClick
  return button
}

// A long list is drawn in part, so that the page stays quick with thousands
// of entries. upTo is how many entries of a list are drawn.
function upTo (list) {
  return shown.get(list) ?? step
}

// The row that ends a long list: how much of it is drawn, a way to draw more,
// and the choice of how much at a time.
function rest (list, total, depth) {
  if (total <= SIZES[0]) return []
  const part = Math.min(upTo(list), total)
  const tr = noteRow(`${part.toLocaleString()} of ${total.toLocaleString()}`, depth)
  tr.dataset.key = `rest of ${list}`
  if (part < total) {
    tr.firstChild.append(textButton('more', 'Show more', () => {
      shown.set(list, part + step)
      draw()
      findFolders()
    }))
  }
  tr.firstChild.append(sizes())
  return [tr]
}

// The choice of how many entries the lists show at a time, which the browser keeps.
function sizes () {
  const choice = el('span', 'sizes', 'per page')
  for (const size of SIZES) {
    const button = el('button', '', size)
    button.type = 'button'
    button.dataset.key = size
    button.ariaPressed = size === step
    button.onclick = () => {
      step = size
      window.localStorage.setItem(SIZE_KEY, size)
      shown.clear()
      draw()
      findFolders()
    }
    choice.append(button)
  }
  return choice
}

// All files that this node and the others list, by their CIDs, with everything
// they can be found by and the nodes that hold them. The own ones come first.
const byName = new Intl.Collator(undefined, { numeric: true })
function catalog () {
  if (entries) return entries
  const found = new Map()
  const add = (id, { Cid, Live, Name = '', Folder = '', Title = '', Keywords = [], Source = '', License = '' }) => {
    const entry = found.get(Cid) ?? { Cid, Name, Folder, Title, Keywords, License, ids: [Cid], text: '', holders: new Set() }
    if (Live) entry.ids.push(Live)
    entry.Name ||= Name
    entry.Title ||= Title
    entry.License ||= License
    if (entry.Keywords.length === 0) entry.Keywords = Keywords
    entry.text += ` ${Name} ${Title} ${Keywords.join(' ')} ${Source} ${License}`.toLowerCase()
    entry.holders.add(id)
    found.set(Cid, entry)
  }
  for (const id of [OWN, ...nodes.keys()]) for (const file of indexes.get(id)?.files ?? []) add(id, file)
  for (const [id, { Files }] of nodes) for (const file of Files) add(id, file)
  // The metadata of every node helps to find a file. Only that of this node and
  // of those that have the file shows, so that nobody renames the files of others.
  for (const id of [...nodes.keys(), OWN]) {
    for (const [cid, said] of indexes.get(id)?.metadata ?? []) {
      const entry = found.get(cid)
      if (!entry) continue
      entry.text += ` ${words(said)}`.toLowerCase()
      if (id === OWN || entry.holders.has(id)) Object.assign(entry, said)
    }
  }
  entries = new Map([...found].sort(([, a], [, b]) =>
    b.holders.has(OWN) - a.holders.has(OWN) || byName.compare(a.Title || a.Name, b.Title || b.Name)))
  return entries
}

function words (said = {}) {
  return Object.values(said).flat().join(' ')
}

// Whether the search is for a file: by words that are all in the text about
// it, by a part of its CID that is long enough to mean it, or by a link that
// holds the CID. The IPNS name of a live collection does for a CID.
function fits (ids, text) {
  return wanted.split(/\s+/).every((word) => text.includes(word)) ||
    ids.map((id) => id.toLowerCase()).some((id) => (wanted.length >= TAIL && id.includes(wanted)) || wanted.includes(id))
}

// The own files that the search is for.
function matching () {
  if (!wanted) return files
  return files.filter((file) => {
    const text = [title(file), words(metadata.get(file.Cid) ?? mirrored.get(file.Cid)), catalog().get(file.Cid)?.text]
    const ids = [file.Cid, collections.get(file.Cid)?.Name].filter(Boolean)
    return fits(ids, text.join(' ').toLowerCase())
  })
}

// What the search finds beyond them.
function elsewhere () {
  if (!wanted) return []
  return [...catalog().values()].filter((entry) => !kept.has(entry.Cid) && fits(entry.ids, entry.text))
}

// The own files that are on the page.
function drawn () {
  return matching().slice(0, upTo(OWN))
}

// Where an entry is listed. The own files and those of other nodes can hold the
// same folder, and it opens only in the list it was clicked in.
function place (list, path) {
  return `${list} ${path}`
}

// A button that opens and closes what key stands for: a folder or a node.
function opener (kind, label, key, onClick) {
  const button = el('button')
  button.type = 'button'
  button.dataset.key = 'name'
  button.ariaExpanded = opened.has(key)
  button.onclick = onClick
  button.append(icon(kind), label)
  return button
}

// A click on the name opens the entry: a folder in place, a file in the
// browser, if the gateway is in reach. The text may be a title, which has the
// name as its tooltip.
function nameCell (list, path, name, text, folder, depth, live) {
  const td = el('td', 'name')
  td.style.setProperty('--depth', depth)
  if (text !== name) td.title = name
  if (folder) {
    const button = opener('folder', text, place(list, path), () => toggle(list, path))
    if (live) button.append(el('span', 'note', ' · live'))
    td.append(button)
  } else if (gateway) td.append(openLink(path, name, text))
  else td.append(icon('file'), text)
  return td
}

// The node a file came from, which for a file that was added here is this one.
// A file that a trusted node passed on names the node that one had it from
// first. The name stands for a peer ID, and a click copies that.
function sourceCell (file) {
  const id = file.Origin || file.From || self
  const td = el('td', 'source')
  if (!id) return td
  if (followedIn(file)) return el('td', 'source note', 'another node') // its name does not tell which
  const button = el('button', 'named', file.Origin ? `${called(id)} via ${called(file.From)}` : called(id))
  button.type = 'button'
  button.dataset.key = 'source'
  button.title = `Copy peer ID ${id}`
  copyOnClick(button, () => id)
  td.append(button)
  return td
}

function row (file) {
  const view = describe(file)
  const path = `/ipfs/${file.Cid}`
  const folder = folders.get(file.Cid)
  const tr = el('tr', file.From ? 'taken' : '')
  tr.dataset.key = place(OWN, path)

  const count = el('td')
  count.append(copies(view))

  const actions = links(path, file.Cid, view.name)
  const remove = action('remove', 'Remove')
  remove.classList.add('quiet')
  remove.onclick = () => removeFile(file, view)
  actions.append(remove)

  tr.append(nameCell(OWN, path, view.name, displayName(file.Cid, view.name), folder, 0, collectionAt(path)), sourceCell(file), count, actions)
  return [tr, ...inside(OWN, path, 1)]
}

// The rows of a folder, if it is open. yours says that it was added here, and
// so was everything in it.
function inside (list, path, depth, yours) {
  if (!opened.has(place(list, path))) return []
  const listing = listings.get(path)
  if (!Array.isArray(listing)) {
    return [noteRow(listing ? 'could not open this folder' : 'opening...', depth)]
  }

  const live = collectionAt(path)
  const editable = list === OWN && live && !live.From
  const rows = editable ? [editRow(live, path, depth)] : []
  for (const entry of listing.slice(0, upTo(place(list, path)))) {
    const child = `${path}/${entry.Name}`
    const folder = entry.Type === 1
    const mine = list !== OWN && (yours || isYours(entry.Hash))
    const tr = el('tr', mine ? 'inside yours' : 'inside')
    tr.dataset.key = place(list, child)
    const note = el('td', 'note', folder ? '' : size(entry.Size))
    const name = nameCell(list, child, entry.Name, displayName(entry.Hash, entry.Name), folder, depth)
    const actions = links(child, entry.Hash, entry.Name)
    if (editable) {
      const remove = action('remove', 'Remove from the collection')
      remove.classList.add('quiet')
      remove.onclick = () => dropItem(live, child, entry.Name)
      actions.append(remove)
    }
    tr.append(name, note, actions)
    rows.push(tr, ...inside(list, child, depth + 1, mine))
  }
  return [...rows, ...rest(place(list, path), listing.length, depth)]
}

// The row on top of a folder in a live collection: what can be added to it.
function editRow (live, path, depth) {
  const top = depth === 1
  const tr = noteRow(top && !live.Published ? 'publishing...' : '', depth)
  tr.dataset.key = `edit ${path}`
  const put = (items) => putItems(live, path, items)
  const offers = [
    textButton('files', 'Add files', () => pick($('picker'), put)),
    textButton('folder', 'Add folder', () => pick($('folder-picker'), put))
  ]
  if (top && live.Archived) {
    offers.push('archived', copier('link', 'Copy link to this version', () => shareLink(shareGateway, path)))
  } else if (top) {
    offers.push(textButton('archive', 'Archive this version', () => change(() => api('eduba/live/archive', { arg: live.Name }))))
  }
  tr.firstChild.append(...offers)
  return tr
}

// The name a node gives itself, which may be none.
function given (id) {
  return id === self ? alias : nodes.get(id)?.Name
}

// What a node is called: its name, or the end of its peer ID without one.
function called (id) {
  return given(id) || `Node ${tail(id)}`
}

function showName () {
  $('name').textContent = self ? called(self) : alias
}

// Asks for the name of this node. Saving an empty one removes it.
async function nameNode () {
  $('later').textContent = alias ? 'Cancel' : 'Later'
  const name = await askName($('node-naming'), alias)
  if (name === undefined || name === alias) return
  alias = name
  showName()
  // the value goes as JSON, which an empty alias needs
  await change(() => api('config', [['arg', 'Eduba.Alias'], ['arg', JSON.stringify(alias)], ['json', true]]))
}

// Any node can give itself any name, so where nodes are told apart the end
// of the peer ID stays in sight.
function nodeName (id) {
  const name = given(id)
  return name ? `${name} (${tail(id)})` : called(id)
}

// Whether an own file was added here, and not taken from another node.
function addedHere (file) {
  return Boolean(file) && !file.From
}

// Whether a CID was added here, by itself or in a folder.
function isYours (cid) {
  const own = kept.get(cid)
  return own ? addedHere(own) : Boolean(catalog().get(cid)?.holders.has(OWN))
}

// Whether a node is offline by all that is known: it did not renew its name in time.
function away (id, after = AWAY_AFTER) {
  return nodes.has(id) && Date.now() - new Date(nodes.get(id).SeenAt) > after
}

// The name of a node that is gone has expired, so there is nothing left to read.
function gone (id) {
  return away(id, NAME_TTL)
}

// Whether files of this node came from id, also through another node.
function isSource (id) {
  return files.some((file) => file.From === id || file.Origin === id)
}

function reachable () {
  return [...nodes.keys()].filter((id) => !gone(id))
}

// The nodes that are listed: the collaborators, the added ones, then the others that were found,
// with those that are away at the end.
function known () {
  const found = [...nodes.keys()].sort((a, b) => away(a) - away(b))
  return new Set([...collaborators, ...peers, ...found])
}

// A node opens like a folder and shows what it publishes.
function nodeRow (id) {
  const listed = nodes.get(id)?.Files || []
  const joined = collaborators.has(id)
  const further = trusted.has(id)
  const tr = el('tr', away(id) ? 'away' : '')
  tr.dataset.key = id

  const td = el('td', 'name')
  const button = opener('node', nodeName(id), id, () => toggleNode(id))
  button.title = id
  td.append(button)

  const notes = [holdings(id)]
  if (joined) notes.unshift(further ? 'trusted' : 'collaborating')
  const yours = held(listed).filter((file) => addedHere(kept.get(file.Cid)))
  const [part, , unit] = amount(yours)
  if (yours.length > 0) notes.push(yours.length === files.filter(addedHere).length ? 'all of yours' : `${part.toLocaleString()} of your ${unit}`)
  if (away(id)) notes.push(`last seen ${ago(nodes.get(id).SeenAt)}`)

  // two rings start a collaboration, three extend it to what the node took
  // from others. The cross ends a collaboration first, and forgets the node
  // after that.
  const actions = el('td', 'actions')
  if (joined) {
    const trust = action('trust', further ? 'Stop replicating data this node holds from others' : 'Replicate data this node holds from others too')
    trust.ariaPressed = further
    trust.onclick = () => (further ? untrust(id) : entrust(id))
    actions.append(trust)
  } else {
    const join = action('collaborate', 'Collaborate')
    join.onclick = () => collaborate(id)
    actions.append(join)
  }
  // before its name has expired the search would only find the node again
  if (joined || peers.has(id) || gone(id)) {
    const drop = action('remove', joined ? 'End collaboration' : 'Forget')
    drop.classList.add('quiet')
    drop.onclick = () => (joined ? leave(id) : forget(id))
    actions.append(drop)
  }

  tr.append(td, el('td', 'note', notes.filter(Boolean).join(' · ')), actions)
  if (!opened.has(id)) return [tr]
  return [tr, ...listed.slice(0, upTo(id)).flatMap((file) => offered(id, file)), ...rest(id, listed.length, 1)]
}

function offered (id, file) {
  const own = kept.has(file.Cid)
  const yours = isYours(file.Cid)
  let note = ''
  if (own) note = yours ? 'added by you' : 'in your files'
  else if (blocked.has(file.Cid)) note = 'removed by you'
  else if (yours) note = 'in one of your folders'
  else if (file.From && !file.Live) note = `from ${nodeName(file.From)}`
  if (folders.get(file.Cid) && file.Count) note = [plural(file.Count, 'file', 'files'), note].filter(Boolean).join(' · ')
  return entryRow(id, file.Cid, { name: title(file), note, depth: 1, ipns: file.Live, yours, take: own ? undefined : () => takeOn(id, file) })
}

// A file or folder in a list of other nodes or of results. ipns is the name of a
// live collection, and take adds the entry here.
function entryRow (list, cid, { name, text = displayName(cid, name), note, depth, ipns, yours, take }) {
  const path = `/ipfs/${cid}`
  const folder = folders.get(cid)
  const tr = el('tr', yours ? 'inside offered yours' : 'inside offered')
  tr.dataset.key = place(list, path)
  const actions = links(path, cid, name, ipns)
  if (take) {
    const add = action('replicate', blocked.has(cid) ? 'Take on again' : 'Add to your files')
    add.onclick = take
    actions.append(add)
  }
  tr.append(nameCell(list, path, name, text, folder, depth, ipns), el('td', 'note', note), actions)
  return [tr, ...inside(list, path, depth + 1, yours)]
}

// A file that the search found, and where it is. A title says more than a name
// like "106590.pdf", so it comes first.
function result (entry) {
  const yours = entry.holders.has(OWN)
  const others = [...entry.holders].filter((id) => id !== OWN)
  let where = yours ? `in ${entry.Folder}` : nodeName(others[0])
  if (!yours && others.length > 1) where += ` and ${others.length - 1} more`
  const name = title(entry)
  const note = [entry.Title && name, where, entry.License].filter(Boolean).join(' · ')
  // anyone can call the folder of another node live, so only the node that is named counts
  const Live = nodes.get(others[0])?.Files.find((file) => file.Cid === entry.Cid)?.Live
  const take = yours ? undefined : () => takeOn(others[0], { ...entry, Live })
  const [tr, ...rows] = entryRow(RESULTS, entry.Cid, { name, text: entry.Title || name, note, depth: 0, ipns: Live, yours, take })
  tr.title = entry.Keywords.join(', ')
  tr.cells[1].title = yours || !entry.Folder ? note : `${note} · in ${entry.Folder}`
  return [tr, ...rows]
}

// The rows below the own files while something is searched for.
function results () {
  if (!wanted) return []
  const found = elsewhere()
  const rows = found.slice(0, upTo(RESULTS)).flatMap(result)
  if (found.length > 0) rows.unshift(noteRow('In folders and on other nodes', 0))
  rows.push(...rest(RESULTS, found.length, 0))
  if (searching) return [...rows, noteRow('searching...', 0)]
  if (found.length === 0 && matching().length === 0) rows.push(noteRow('no file found', 0))
  const missed = [...known()].filter((id) => !gone(id) && !indexes.get(id)?.read).length
  if (missed > 0) rows.push(noteRow(`${missed} ${missed === 1 ? 'node was' : 'nodes were'} not reached`, 0))
  return rows
}

async function toggle (list, path) {
  if (opened.delete(place(list, path))) return draw()
  opened.add(place(list, path))
  // a folder that could not be read is read again when it is opened next
  if (!Array.isArray(listings.get(path))) listings.delete(path)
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

// The other nodes as a graph, with this one and those that another one collaborates
// with. It is drawn again only if something behind it changed.
let graphed = []
function graph () {
  const width = $('graph').clientWidth
  const listed = known()
  if (!self || width === 0) return
  const now = [width, alias, files, ...[...listed].flatMap((id) => [nodes.get(id), away(id), collaborators.has(id), trusted.has(id)])]
  if (now.length === graphed.length && now.every((value, i) => value === graphed[i])) return
  graphed = now

  const states = new Map([...listed].slice(0, MOST).map((id) => [id, nodes.get(id)?.Files ?? []]))
  const links = [...states].flatMap(([id, entries]) => bonds(id, entries))
  // this node knows whom it collaborates with, the rest it added file by file
  const sources = files.filter((file) => file.From && !followedIn(file)).map((file) => file.From)
  for (const id of new Set([...collaborators, ...sources])) {
    const bond = trusted.has(id) ? 'trust' : ''
    links.push({ from: self, to: id, bond: collaborators.has(id) ? bond : 'weak' })
  }
  states.set(self, files)
  for (const { to } of links) if (!states.has(to) && states.size < MOST) states.set(to, [])

  // not every node says how many files an entry is, but another one may
  const counts = new Map([...states.values()].flat().filter((file) => file.Count).map((file) => [file.Cid, file.Count]))
  const points = [...states].map(([id, entries]) => {
    const cids = held(entries).map((file) => file.Cid)
    const size = cids.reduce((sum, cid) => sum + (counts.get(cid) ?? 1), 0)
    let kind = nodes.has(id) ? '' : 'unknown'
    if (id === self) kind = 'self'
    else if (away(id)) kind = 'away'
    return {
      id,
      name: called(id),
      note: id === self ? 'this node' : holdings(id),
      kind,
      radius: 6 + 4 * Math.log10(1 + size),
      cids: new Set(cids),
      listed: listed.has(id)
    }
  })
  drawGraph($('graph').firstElementChild, points, links.filter(({ from, to }) => states.has(from) && states.has(to)), openNode)
}

// Shows the other nodes as a list or as a graph.
function view (name) {
  for (const button of $('view').children) button.ariaPressed = button.value === name
  $('graph').hidden = name !== 'graph'
  $('found').parentElement.hidden = name === 'graph'
  draw()
}

// Shows a node of the graph in the list, where everything can be done with it.
function openNode (id) {
  opened.add(id)
  view('list')
  const row = [...$('found').rows].find((tr) => tr.dataset.key === id)
  row.scrollIntoView({ block: 'nearest' })
  row.querySelector('button').focus()
  findFolders()
  readIndexes()
}

function toggleNode (id) {
  if (!opened.delete(id)) opened.add(id)
  draw()
  findFolders()
  readIndexes()
}

// The next entry on the page that may be a file or a folder.
function undecided () {
  const theirs = [...nodes].flatMap(([id, state]) => (opened.has(id) ? state.Files.slice(0, upTo(id)) : []))
  return [...drawn(), ...theirs, ...elsewhere().slice(0, upTo(RESULTS))].find((file) => !folders.has(file.Cid))
}

// A registration does not say if it is a file or a folder, the node has to
// look. It looks for the entries that are drawn.
let looking = false
async function findFolders () {
  if (looking) return
  looking = true
  for (let file = undecided(); file; file = undecided()) {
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

// An index gives the name of a file after the folders it is in.
function fromIndex ({ Path = '', ...file }) {
  const folders = Path.split('/')
  const Name = folders.pop()
  return { ...file, Name, Folder: folders.join('/') }
}

async function readIndex (id) {
  const last = indexes.get(id)
  const index = { cid: nodes.get(id)?.Index, files: last?.files ?? [], metadata: last?.metadata ?? new Map(), read: false }
  try {
    // of a node that is gone there is only what this one mirrored
    const [answer] = await api('eduba/index', id === OWN ? {} : { arg: id, timeout: '20s', cached: true, offline: gone(id) })
    index.files = answer.Files.map(fromIndex)
    index.metadata = new Map(Object.entries(answer.Metadata ?? {}))
    index.read = true
    for (const file of index.files) folders.set(file.Cid, false)
  } catch {
    // out of reach, what was read before stays
  }
  indexes.set(id, { ...index, at: Date.now() })
  entries = undefined
  draw()
}
const readInTurn = limit(2, readIndex)

// Whether to read an index: for the first time, again after it did not work,
// or because the node has published another one. This node does not say when its
// own changes.
function outdated (id) {
  const last = indexes.get(id)
  if (last && Date.now() - last.at < INDEX_TTL) return false
  return id === OWN || !last?.read || last.cid !== nodes.get(id).Index
}

// A search and the dialog for metadata need the indexes of all nodes, and an open
// node that of this one, to mark the files that were added here.
let searching = false
async function readIndexes () {
  if (searching) return
  let needed = []
  if (wanted || editing) needed = [OWN, ...[...nodes.keys()].filter((id) => !gone(id) || isSource(id))]
  else if ([...nodes.keys()].some((id) => opened.has(id))) needed = [OWN]
  const due = needed.filter(outdated)
  if (due.length === 0) return
  searching = true
  await Promise.all(due.map(readInTurn))
  searching = false
  draw()
  findFolders()
}

function draw () {
  const found = matching()
  redraw($('files'), [...found.slice(0, upTo(OWN)).flatMap(row), ...rest(OWN, found.length, 0)])
  $('list').hidden = found.length === 0
  $('empty').hidden = files.length > 0 || Boolean(wanted)
  redraw($('results'), results())
  redraw($('found'), [...known()].flatMap(nodeRow))
  $('nodes').hidden = known().size === 0
  graph()
  if (editing) $('metadata-others').replaceChildren(...remarks(editing))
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
  if (error.message.includes('invalid peer ID')) return 'This is not a peer ID.'
  if (error.message.includes('not an invite code')) return 'This is not an invite code.'
  if (error.message.includes('not confirmed')) return 'No peer was found using this code. Try again in a minute or request a new code.'
  if (error.message.includes('cannot add itself')) return 'This is this node itself.'
  if (error.message.includes('already registered')) return 'already in your files'
  if (error.message.includes('not enabled')) return 'replication is switched off on this device'
  return error.message
}

// An item becomes one entry of the list: a file, or a folder with all its parts.
// Once all are uploaded, the user is asked for the metadata of each.
async function addItems (items) {
  const uploaded = []
  for (const item of items) {
    const j = job(item.name)
    try {
      if (item.parts.length === 0) throw new Error('this folder is empty')
      const added = await upload(item.parts, j.progress)
      const root = added.find((entry) => entry.Name === item.name)
      folders.set(root.Hash, item.parts[0].path !== item.name)
      await api('pin/ondemand/add', { arg: root.Hash, name: item.name, adopt: true })
      uploaded.push([`/ipfs/${root.Hash}`, root.Hash, item.name])
      j.done()
    } catch (error) {
      j.fail(error)
    }
    await refresh()
  }
  while (uploaded.length > 0) {
    const dismiss = uploaded.length > 1 ? `Skip all ${uploaded.length}` : 'Skip'
    if (!await editMetadata(...uploaded.shift(), { dismiss })) return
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

function addLink ({ path, name }) {
  return withJob(name, () => api(isCollection(path) ? 'eduba/live/follow' : 'pin/ondemand/add', { arg: path, name }))
}

// Copies items into a folder of a live collection, where they replace what has
// the same name.
async function putItems (live, path, items) {
  const replaced = items.filter(({ name }) => listings.get(path)?.some((entry) => entry.Name === name))
  if (replaced.length > 0) {
    const what = replaced.length === 1 ? `"${replaced[0].name}"` : `${replaced.length} of these files`
    if (!await ask(`Replace ${what}?`, [['', 'Cancel'], ['ok', 'Replace', true]])) return
  }
  await withJob(items.length === 1 ? items[0].name : `${items.length} files`, async (onProgress) => {
    // The upload is pinned by a folder around it that is one of a kind, so that this
    // never touches the pin of a folder which is here already.
    const folder = `upload-${Date.now()}`
    const parts = items.flatMap((item) => item.parts).map(({ path, file }) => ({ path: `${folder}/${path}`, file }))
    const added = await upload(parts, onProgress, { 'wrap-with-directory': true, 'pin-name': 'eduba:upload' })
    const hash = (name) => added.find((entry) => entry.Name === name).Hash
    try {
      await api('eduba/live/put', [['arg', live.Name], ['arg', hash(folder)], ['to', inFolder(path).join('/')]])
    } finally {
      await api('pin/rm', { arg: hash('') })
    }
  })
}

async function dropItem (live, path, name) {
  if (!await ask(`Remove "${name}" from this collection?`, [['', 'Keep'], ['ok', 'Remove', true]])) return
  await change(() => api('eduba/live/drop', [['arg', live.Name], ['arg', inFolder(path).join('/')]]))
}

// Makes a folder a live collection, or the collection live an archive again. Of a
// folder that was just added no archive stays, since nobody has its link yet.
async function setLive (cid, name, live, added) {
  if (!live) return change(() => api('eduba/live/add', { arg: cid, replace: added }))
  const question = `Make "${displayName(cid, name)}" an archive? Nobody can change it any more, and the link to the live collection stops working. This cannot be undone.`
  if (!await ask(question, [['', 'Keep it live'], ['ok', 'Make it an archive', true]])) return
  await change(() => api('eduba/live/rm', { arg: live.Name }))
}

// Shows a job by its name while request adds something to the files.
async function withJob (name, request) {
  const j = job(name)
  try {
    await request(j.progress)
    j.done()
  } catch (error) {
    j.fail(error)
  }
  await refresh()
}

// Runs a change on the node and shows the list as it is afterwards.
async function change (request) {
  try {
    await request()
    banner('')
  } catch (error) {
    banner(explain(error))
  }
  await refresh()
  draw()
}

async function removeFile (file, view) {
  // a collaborator's file would come back with its next list, so it is blocked
  const lists = (id) => nodes.get(id)?.Files?.some((listed) => listed.Cid === file.Cid && !listed.From)
  const source = [...collaborators].find((id) => id === file.From || lists(id))
  const name = displayName(file.Cid, view.name)
  let question = view.here
    ? `Remove "${name}"? This device deletes its copy.`
    : `Remove "${name}" from your files?`
  const live = collections.get(file.Cid)
  if (live?.From) question += ' It no longer follows this live collection.'
  else if (live) question += ' Nobody can change the collection any more, and its link stops working.'
  if (metadata.has(file.Cid)) question += ' Its metadata goes too.'
  if (source) question += ` ${nodeName(source)} lists it, and this device will not take it on again.`
  if (!await ask(question, [['', 'Keep'], ['ok', 'Remove', true]])) return

  await change(async () => {
    let cid = file.Cid
    // it may have got another version in the meantime
    if (live) [{ Cid: cid }] = await api(live.From ? 'eduba/live/unfollow' : 'eduba/live/rm', { arg: live.Name })
    await api(source ? 'eduba/block/add' : 'pin/ondemand/rm', { arg: cid })
    if (source) blocked.add(cid)
    if (metadata.has(cid)) await changeMetadata('rm', { arg: cid })
  })
}

async function readMetadata () {
  const [answer] = await api('eduba/metadata/ls')
  metadata = new Map(Object.entries(answer.Metadata))
  mirrored = new Map(Object.entries(answer.Mirrored ?? {}))
  draw()
}

async function changeMetadata (cmd, params) {
  await api(`eduba/metadata/${cmd}`, params)
  if (indexes.has(OWN)) indexes.get(OWN).at = 0 // it has changed as well
  await readMetadata()
}

// What a node says about a file or folder. The words of its user come first.
function saidBy (id, cid) {
  const index = indexes.get(id)
  return index?.metadata.get(cid) ?? index?.files.find((file) => file.Cid === cid) ?? {}
}

// What the other nodes say, in one line for those that say the same, as a node
// does that has the file from another one.
function remarks (cid) {
  const same = Map.groupBy(nodes.keys(), (id) => {
    const { Title, Keywords, Source, License } = saidBy(id, cid)
    return JSON.stringify({ Title, Keywords, Source, License })
  })
  return [...same].map(([said, ids]) => remark(ids.map(nodeName).join(', '), JSON.parse(said))).filter(Boolean)
}

// Shows what is said about a file or folder, and changes what this node says.
// Resolves with the choice of the user, which is empty for the button to dismiss.
// Of one that was just added, dismiss is the label of that button. ipns is the
// name of a live collection in a list of other nodes.
async function editMetadata (path, cid, name, { dismiss, ipns } = {}) {
  if (!metadata.has(cid) && outdated(OWN)) await readIndex(OWN)
  await dialogsClosed()
  const own = metadata.get(cid)
  fillMetadata(own ?? mirrored.get(cid) ?? saidBy(OWN, cid))
  $('metadata-name').textContent = name
  const [print, link] = copiers(path, cid, ipns)
  $('metadata-cid').replaceChildren(el('span', '', print.value), print, link)
  $('metadata-dismiss').textContent = dismiss ?? 'Cancel'
  $('metadata-remove').hidden = !own
  const live = collections.get(cid)
  const box = $('metadata-live').firstChild
  $('metadata-live').hidden = !folders.get(cid) || !addedHere(kept.get(cid)) || Boolean(live?.From)
  const added = dismiss !== undefined
  box.checked = Boolean(live)
  box.onchange = () => { $('metadata-stays').hidden = added || Boolean(live) || !box.checked }
  box.onchange()

  editing = cid
  draw()
  readIndexes()
  const choice = await openDialog($('metadata'))
  editing = ''
  // an upload may have given the collection another version in the meantime
  if (live) cid = [...collections.values()].find(({ Name }) => Name === live.Name)?.Cid ?? cid
  if (choice === 'remove') await change(() => changeMetadata('rm', { arg: cid }))
  const changed = changedMetadata()
  if (choice === 'save' && changed.length > 0) {
    await change(() => changeMetadata('set', [['arg', cid], ...changed]))
  }
  if (choice === 'save' && box.checked !== Boolean(live)) await setLive(cid, name, live, added)
  return choice
}

// The dialog can take a moment to open, and further clicks do nothing until it is closed.
let opening = false
async function openMetadata (path, cid, name, ipns) {
  if (opening) return
  opening = true
  await editMetadata(path, cid, name, { ipns })
  opening = false
}

async function takeOn (id, file) {
  let choice = 'version'
  if (file.Live) {
    const question = `"${title(file)}" is a live collection. Should this device also fetch what its owner adds later?`
    choice = await ask(question, [['', 'Cancel'], ['version', 'Only this version'], ['follow', 'Follow it']])
    if (!choice) return
  }
  if (blocked.has(file.Cid)) {
    await change(async () => {
      await api('eduba/block/rm', { arg: file.Cid })
      blocked.delete(file.Cid)
    })
  }
  if (choice === 'follow') return addLink({ path: `/ipns/${file.Live}`, name: title(file) })
  await withJob(title(file), () => api('eduba/take', [['arg', id], ['arg', file.Cid], ['name', file.Name || '']]))
  await readMetadata()
}

async function collaborate (id) {
  const question = `Collaborate with ${nodeName(id)}?

This device will replicate every file that node adds, now and later, without asking you again. It fetches, stores and announces them before you have seen them.

You can remove single files afterwards and end the collaboration at any time.`
  if (!await ask(question, [['', 'Cancel'], ['ok', 'Collaborate']])) return

  await change(async () => {
    await api('eduba/collab/add', { arg: id, timeout: '120s' })
    collaborators.add(id)
    peers.add(id)
  })
}

// Trusting a collaborator makes its choice of other nodes count here: this
// device takes what that node took from them.
async function entrust (id) {
  const question = `Trust ${nodeName(id)} further?

This device will also replicate the files that node took from other nodes, now and later, without asking you again. Whom it takes files from is its choice, not yours.

You can take this back at any time.`
  if (!await ask(question, [['', 'Cancel'], ['ok', 'Trust']])) return

  await change(async () => {
    await api('eduba/trust/add', { arg: id, timeout: '120s' })
    trusted.add(id)
  })
}

async function untrust (id) {
  const question = `Stop replicating what ${nodeName(id)} took from other nodes? This device removes those files from your list. The files that node added itself stay.`
  if (!await ask(question, [['', 'Keep'], ['ok', 'Stop', true]])) return

  await change(async () => {
    await api('eduba/trust/rm', { arg: id })
    trusted.delete(id)
  })
}

// With an invite code the node that handed it out collaborates with this
// one. Resolves with that node, or with nothing when the user declines.
async function accept (code) {
  const question = `Accept this invite?

The node that sent it will collaborate with this device: it replicates every file you add, now and later.

This device does not replicate the files of that node. To do that as well, start a collaboration with it yourself.`
  if (!await ask(question, [['', 'Cancel'], ['ok', 'Accept']])) return ''

  const [host] = await api('eduba/invite/accept', { arg: code, timeout: '120s' })
  return host.ID
}

// The envelope works once the node has said if it has an invite code. With
// one it stands out, and the cross that withdraws the code shows up.
function showInvite () {
  const label = invite ? 'Copy invite code' : 'Create an invite code'
  $('invite').title = label
  $('invite').ariaLabel = label
  $('invite').classList.toggle('quiet', !invite)
  $('invite').disabled = false
  $('withdraw').hidden = !invite
}

async function createInvite () {
  // whoever accepts the code lists this node by its name
  if (!alias) await nameNode()

  const question = `Create an invite code?

This device collaborates with everyone who accepts the code, without asking you again: it replicates every file they add, now and later. They replicate your files only if they start a collaboration themselves.

One code serves everyone you pass it to, so pass it only to people you trust. You can withdraw it and end any collaboration at any time.`
  if (!await ask(question, [['', 'Cancel'], ['ok', 'Create code']])) return

  await change(async () => {
    const [created] = await api('eduba/invite/new')
    invite = created.Code
  })
  showInvite()
}

async function withdrawInvite () {
  const question = 'Withdraw the invite code? No more nodes can join with it. The collaborations it started stay until you end them.'
  if (!await ask(question, [['', 'Keep'], ['ok', 'Withdraw', true]])) return

  await change(async () => {
    await api('eduba/invite/rm')
    invite = ''
  })
  showInvite()
}

// A node that is still found on the network comes back with the next search.
async function forget (id) {
  await change(async () => {
    await api('eduba/peer/rm', { arg: id })
    peers.delete(id)
    nodes.delete(id)
    indexes.delete(id)
    entries = undefined
    opened.delete(id)
  })
}

async function leave (id) {
  const question = `End the collaboration with ${nodeName(id)}? This device can keep the files it took from that node, or remove them.`
  const answer = await ask(question, [['', 'Cancel'], ['keep', 'Keep its files'], ['prune', 'Remove its files', true]])
  if (!answer) return

  await change(async () => {
    await api('eduba/collab/rm', { arg: id, prune: answer === 'prune' })
    collaborators.delete(id)
    trusted.delete(id)
  })
}

// How far the AI is, which is empty without a key.
function aiProgress ({ Active, Files, Described, NameOnly, Problem }) {
  if (!Active) return Problem ? `Off: ${Problem}` : ''
  if (Files === 0) return 'No files described yet.'
  let text = `${Described.toLocaleString()} of ${Files.toLocaleString()} files described`
  if (NameOnly > 0) text += `, ${NameOnly.toLocaleString()} found by name only`
  if (Problem) return `${text}. Waiting: ${Problem}`
  return Described + NameOnly < Files ? `${text}. Working on the rest.` : text
}

async function showAI () {
  const [state] = await api('eduba/ai/show')
  const progress = aiProgress(state)
  const host = new URL(state.Endpoint).host
  $('ai').classList.toggle('quiet', !state.Active)
  $('ai').title = progress ? `AI keywords: ${progress}` : 'AI keywords'
  $('ai-status').textContent = progress
  $('ai-status').hidden = !progress
  $('ai-status').classList.toggle('failed', Boolean(state.Problem))
  $('ai-remove').hidden = !progress
  $('ai-key').placeholder = state.Active ? 'Saved. Enter another one to replace it' : ''
  $('ai-host').textContent = host === GOOGLE ? 'Google' : host
  $('ai-get').hidden = host !== GOOGLE
}

async function setAI () {
  await showAI()
  const timer = setInterval(() => showAI().catch(() => {}), 4000)
  const choice = await openDialog($('ai-dialog'))
  clearInterval(timer)
  const key = $('ai-key').value.trim()
  $('ai-key').value = ''
  if (choice === 'remove') await change(() => api('eduba/ai/rm'))
  if (choice === 'save' && key) await change(() => send('eduba/ai/set', key))
  await showAI()
}

// Asks the node to count the copies of some files now, up to one more than a file should have.
async function countNow (some) {
  const cids = some.map((file) => ['arg', file.Cid])
  const answer = await api('pin/ondemand/ls', [['live', true], ['num-providers', target + 1], ...cids])
  return answer.filter((file) => !file.ProvidersUnknown)
}

// Counts for the files that are drawn: every count is a lookup in the network.
let expiry // the timer that drops the live counts
async function checkNow () {
  const some = drawn()
  if (some.length === 0) return
  const button = $('check')
  button.disabled = true
  try {
    // a count may miss copies that the node knows of
    for (const file of await countNow(some)) live.set(file.Cid, Math.max(file.Providers, file.KnownProviders ?? 0))
    // the node checks them as well, so its own count is up to date when these are dropped
    await api('pin/ondemand/check', some.map((file) => ['arg', file.Cid]))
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

// The node stops counting the copies of a file once there are enough.
// Whether there is one more, which the plus stands for, takes another
// lookup. The page asks for it while it is open, for the files that have
// just enough and are drawn: a few at a time, and each one again after MORE_TTL.
let counting = false
async function countMore () {
  if (counting) return
  const now = Date.now()
  const due = drawn()
    .filter((file) => counted(file) === target && now - (asked.get(file.Cid) ?? 0) > MORE_TTL)
    .slice(0, MORE_AT_ONCE)
  if (due.length === 0) return

  counting = true
  for (const file of due) asked.set(file.Cid, now)
  try {
    for (const file of await countNow(due)) more.set(file.Cid, file.Providers)
    draw()
  } catch {
    // without an answer the count of the node stays
  }
  counting = false
}

// Takes over the live collections. The next version of one has the same folders
// open as the one before.
function showCollections (lives) {
  const before = new Map([...collections.values()].map((live) => [live.Name, live.Cid]))
  collections = new Map(lives.map((live) => [live.Cid, live]))
  const changed = lives.filter(({ Name, Cid }) => before.has(Name) && before.get(Name) !== Cid)
  for (const { Name, Cid } of changed) {
    folders.set(Cid, true)
    const root = place(OWN, `/ipfs/${before.get(Name)}`)
    for (const key of [...opened].filter((key) => key.startsWith(root))) {
      opened.delete(key)
      const path = `/ipfs/${Cid}${key.slice(root.length)}`
      if (shown.has(key)) shown.set(place(OWN, path), shown.get(key))
      toggle(OWN, path)
    }
  }
  if (changed.length > 0) readMetadata().catch(() => {})
}

// Runs every few seconds, and draws the list only if it changed.
let listed = ''
async function refresh () {
  let answer, lives
  try {
    [answer, lives] = await Promise.all([
      api('pin/ondemand/ls'), api('eduba/live/ls').catch(() => [...collections.values()])
    ])
  } catch {
    return // nodeStatus reports a node that is down
  }
  const text = JSON.stringify([answer, lives])
  if (text !== listed) {
    listed = text
    files = answer.sort((a, b) => b.CreatedAt.localeCompare(a.CreatedAt))
    kept = new Map(files.map((file) => [file.Cid, file]))
    showCollections(lives)
    draw()
  }
  findFolders()
  readIndexes()
  countMore()
}

async function readNode (id, timeout) {
  const [state] = await api('eduba/show', { arg: id, timeout })
  nodes.set(id, { ...state, AskedAt: new Date().toISOString() })
  entries = undefined
  draw()
}

// Any peer can pin the marker. One is listed as a node once its files can be
// read. Most of those that take long are out of reach, so they wait for a second
// try in a queue of their own and do not hold up the others.
const readSoon = limit(2, (id) => readNode(id, '3s'))
const readLate = limit(2, (id) => readNode(id, '60s'))
const reading = new Set() // peer IDs that are in one of the queues
async function look (id) {
  if (reading.has(id)) return
  reading.add(id)
  await readSoon(id).catch(() => readLate(id)).catch(() => {})
  reading.delete(id)
}

// Whether that is not worth asking for again.
function lately (time) {
  return Date.now() - new Date(time) < ASK_TTL
}

// Lists the other nodes and asks for those that neither the node nor another page
// just asked for.
async function findNodes () {
  try {
    const [added, seen, joined, further, left, waiting, [own]] = await Promise.all([
      api('eduba/peer/ls'), api('eduba/peer/seen'), api('eduba/collab/ls'), api('eduba/trust/ls'),
      api('eduba/block/ls'), api('eduba/unlisted'), api('eduba/invite/show')
    ])
    for (const { ID, ...state } of seen) nodes.set(ID, state)
    entries = undefined
    peers = new Set(added.map((peer) => peer.ID))
    collaborators = new Set(joined.map((peer) => peer.ID))
    trusted = new Set(further.map((peer) => peer.ID))
    blocked = new Set(left.map((entry) => entry.Cid))
    unlisted = new Map(waiting.map((file) => [file.Cid, file.DropAt]))
    invite = own.Code
    showInvite()
    draw()
    // any other that is gone is read again once the search finds it, so that the rest does not wait
    for (const id of new Set([...collaborators, ...peers, ...reachable()])) {
      if (!lately(nodes.get(id)?.AskedAt)) look(id)
    }
    if (lately(window.localStorage.getItem(SEARCH_KEY))) return
    window.localStorage.setItem(SEARCH_KEY, new Date().toISOString())
    await stream('eduba/nodes', { num: SOUGHT }, ({ ID }) => { if (!nodes.has(ID) || gone(ID)) look(ID) })
  } catch {
    // without a connection the list stays as it is
  }
}

async function loadConfig () {
  const [config] = await api('config/show')
  target = config.OnDemandPinning?.ReplicationTargetMin ?? target

  const address = [].concat(config.Addresses?.Gateway || [])[0] || ''
  gateway = gatewayURL(address, window.location.hostname)

  $('invisible').hidden = Boolean(config.Eduba?.Visible)
  alias = config.Eduba?.Alias || ''
  shareGateway = config.Eduba?.ShareGateway || ''
  $('ai').hidden = config.Eduba?.Search === false
  $('metadata-public').hidden = !config.Eduba?.Visible || config.Eduba?.Search === false
  showName()

  if (!config.Experimental?.OnDemandPinningEnabled) {
    banner('This node is not set up for Eduba. Apply the "eduba" profile and restart it.')
    return
  }
  // nobody reads the name of an invisible node
  if (config.Eduba?.Visible && !alias) nameNode()
}

// Peers, and whether others can reach this device.
async function nodeStatus () {
  const node = $('node')
  try {
    const [[swarm], [nat], [id]] = await Promise.all([api('swarm/peers'), api('swarm/addrs/autonat'), api('id')])
    const connected = swarm.Peers?.length || 0
    if (self !== id.ID) {
      self = id.ID
      showName()
      draw() // the files that were added here show it as their source
    }
    node.className = connected > 0 ? '' : 'down'
    if (connected === 0) {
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
    node.textContent = `${connected} ${connected === 1 ? 'peer' : 'peers'} · ${reach}`
  } catch {
    node.className = 'down'
    node.textContent = 'not running'
  }
}

async function storage () {
  try {
    const [repo] = await api('repo/stat', { 'size-only': true })
    $('storage').textContent = `${size(repo.RepoSize)} of ${size(repo.StorageMax)} used`
    $('storage').hidden = false
  } catch {
    $('storage').hidden = true
  }
}

function every (ms, fn) {
  fn()
  setInterval(() => { if (!document.hidden) fn() }, ms)
}

// Has the user choose files or a folder, and hands them to then.
let receive = addItems
function pick (picker, then) {
  receive = then
  picker.click()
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
  pick($('picker'), addItems)
}
$('picker').onchange = (e) => {
  receive([...e.target.files].map((file) => ({ name: file.name, parts: [{ path: file.name, file }] })))
  e.target.value = ''
}

$('choose-folder').onclick = () => {
  adding.close()
  pick($('folder-picker'), addItems)
}
$('folder-picker').onchange = (e) => {
  const parts = [...e.target.files]
    .map((file) => ({ path: file.webkitRelativePath, file }))
    .filter((part) => !part.path.split('/').slice(1).some(hidden))
  if (parts.length > 0) receive([{ name: parts[0].path.split('/')[0], parts }])
  e.target.value = ''
}

$('link').oninput = () => $('link').setCustomValidity('')
$('add-link').onsubmit = async (e) => {
  e.preventDefault()
  const link = parseLink($('link').value)
  if (!link) {
    $('link').setCustomValidity('This is not a link or fingerprint.')
    $('link').reportValidity()
    return
  }
  adding.close()
  $('link').value = ''
  // a link says where a file is, not what it is called
  $('file-follows').hidden = !isCollection(link.path)
  const name = await askName($('file-naming'), link.name)
  if (name) addLink({ ...link, name })
}

$('peer').oninput = () => $('peer').setCustomValidity('')
$('add-peer').onsubmit = async (e) => {
  e.preventDefault()
  const entry = $('peer').value.trim()
  if (!entry) return
  let id = entry
  // an invite code can take a while, the button shows that it is being looked at
  const button = e.target.querySelector('button')
  button.disabled = true
  try {
    if (INVITE.test(entry)) id = await accept(entry)
    else await api('eduba/peer/add', { arg: entry })
  } catch (error) {
    $('peer').setCustomValidity(explain(error))
    $('peer').reportValidity()
    return
  } finally {
    button.disabled = false
  }
  if (!id) return
  // it is listed at once and opens to show its files as soon as they are read
  peers.add(id)
  $('peer').value = ''
  openNode(id)
  readNode(id, '60s').catch(() => {})
}

copyOnClick($('name'), () => self)

for (const button of $('view').children) button.onclick = () => view(button.value)
window.addEventListener('resize', graph)

$('rename').append(icon('edit'))
$('rename').onclick = nameNode

// The first click creates the code, every later one copies it. A browser
// that takes a fresh click for its clipboard copies with the next one.
$('invite').append(icon('invite'), icon('done'))
$('invite').onclick = async () => {
  if (!invite) await createInvite()
  if (invite) copy($('invite'), invite).catch(() => {})
}
$('withdraw').append(icon('remove'))
$('withdraw').onclick = withdrawInvite

$('ai').append(icon('ai'))
$('ai').onclick = () => setAI().catch((error) => banner(explain(error)))

$('check').append(icon('refresh'))
$('check').onclick = checkNow

$('filter').oninput = () => {
  wanted = $('filter').value.trim().toLowerCase()
  shown.delete(OWN)
  shown.delete(RESULTS)
  readIndexes()
  draw()
  findFolders()
}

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
  adding.close()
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
  every(60000, () => showAI().catch(() => {}))
  every(5 * 60000, () => readMetadata().catch(() => {}))
  every(5 * 60000, findNodes)
})
