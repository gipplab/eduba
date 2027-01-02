// The nodes as a graph: who collaborates with whom, and who has the same files.

const NEAR = 0.25 // distance of two nodes with the same files, if two that share none are 1 apart
const LINKED = 0.65 // the most for two that are linked
const ROUNDS = 150 // after as many the nodes have come to rest
const UNIT = 260 // pixels of the distance 1, if there is room for it
const SIDE = 60 // pixels that stay free next to a node, and above and below it, for its name
const ABOVE = 30
const BELOW = 66
const NAME = 40 // pixels below a node that its name and note take
const GAP = 40 // pixels between two nodes, so that an arrow can be seen
const HEIGHT = 420 // pixels of the picture, unless many nodes need more
const ROOM = 24000 // square pixels for a node, its name and the lines
const LETTERS = 16 // of a name that are drawn

const places = new Map() // id -> where a node was, so that it stays about there

// The bonds of a node: to those that it collaborates with, stronger to those that
// it trusts, and weak to any other that it has files from. If it does not tell whom
// it collaborates with, its files have to do: one that was passed on comes only from
// a node it trusts, and a single one is a weak bond. A live collection does not tell
// whose it is.
export function bonds (from, { Files = [], Collaborators, Trusted = [] } = {}) {
  const taken = Map.groupBy(Files.filter((file) => file.From && !file.Live), (file) => file.From)
  const found = new Map([...taken].map(([to, entries]) => {
    if (Collaborators) return [to, 'weak']
    const bond = entries.length === 1 ? 'weak' : ''
    return [to, entries.some((file) => file.Origin) ? 'trust' : bond]
  }))
  for (const to of Collaborators ?? []) found.set(to, '')
  for (const to of Trusted) found.set(to, 'trust')
  found.delete(from)
  return [...found].map(([to, bond]) => ({ from, to, bond }))
}

// Draws nodes with an id, name, note, kind, radius and the Set of their cids. A
// click on one that is listed calls open with its id.
export function drawGraph (svg, nodes, links, open) {
  const width = svg.clientWidth
  const height = Math.max(HEIGHT, ROOM * nodes.length / width)
  svg.style.height = `${height}px`

  const spots = fit(arrange(nodes, links), nodes, width, height)
  const at = new Map(nodes.map((node, i) => [node.id, { ...spots[i], radius: node.radius, half: wide(node) / 2 }]))
  const lines = links.map(({ from, to, bond }) => {
    const both = links.some((other) => other.from === to && other.to === from)
    return line(at.get(from), at.get(to), bond, both)
  })
  const points = nodes.map((node) => point(node, at.get(node.id), open))

  const picture = svg.querySelector('g')
  const focused = picture.querySelector(':focus')?.dataset.key
  picture.replaceChildren(...lines, ...points)
  points.find((node) => node.dataset.key === focused)?.focus({ preventScroll: true })
}

// How much of what two nodes have is the same, from 0 to 1.
function likeness (a, b) {
  const shared = [...a].filter((cid) => b.has(cid)).length
  return shared / (a.size + b.size - shared) || 0
}

// Moves every node to where its distances to all others fit best, until they
// have come to rest (stress majorization).
function arrange (nodes, links) {
  const linked = new Set(links.flatMap(({ from, to }) => [`${from} ${to}`, `${to} ${from}`]))
  const distances = nodes.map((a) => nodes.map((b) => {
    const distance = 1 - (1 - NEAR) * likeness(a.cids, b.cids)
    return linked.has(`${a.id} ${b.id}`) ? Math.min(distance, LINKED) : distance
  }))
  const spots = nodes.map(({ id }, i) => {
    const angle = 2 * Math.PI * i / nodes.length
    return places.get(id) ?? { x: Math.cos(angle) / 2, y: Math.sin(angle) / 2 }
  })
  for (let round = 0; round < ROUNDS && nodes.length > 1; round++) {
    spots.forEach((spot, i) => {
      let [x, y, total] = [0, 0, 0]
      spots.forEach((other, j) => {
        if (i === j) return
        const distance = distances[i][j]
        const stretch = distance / (Math.hypot(spot.x - other.x, spot.y - other.y) || 1)
        const weight = distance ** -2
        x += weight * (other.x + stretch * (spot.x - other.x))
        y += weight * (other.y + stretch * (spot.y - other.y))
        total += weight
      })
      spots[i] = { x: x / total, y: y / total }
    })
  }
  places.clear()
  nodes.forEach(({ id }, i) => places.set(id, spots[i]))
  return spots
}

// Brings the spots to the size of the picture, and moves nodes apart whose names
// would cover each other: to the side first, then up and down, where there is room.
function fit (spots, nodes, width, height) {
  const [left, right] = range(spots.map(({ x }) => x))
  const [top, bottom] = range(spots.map(({ y }) => y))
  if ((right - left - (bottom - top)) * (width - height) < 0) { // wide in a tall picture, or the other way round
    return fit(spots.map(({ x, y }) => ({ x: y, y: x })), nodes, width, height)
  }
  const scale = Math.min(UNIT, (width - 2 * SIDE) / (right - left || 1), (height - ABOVE - BELOW) / (bottom - top || 1))
  const fitted = spots.map(({ x, y }) => ({
    x: width / 2 + (x - (left + right) / 2) * scale,
    y: (height + ABOVE - BELOW) / 2 + (y - (top + bottom) / 2) * scale
  }))
  for (let round = 0; round < ROUNDS; round++) {
    fitted.forEach((a, i) => fitted.slice(0, i).forEach((b, j) => {
      const x = (wide(nodes[i]) + wide(nodes[j])) / 2 - Math.abs(a.x - b.x)
      const y = nodes[i].radius + nodes[j].radius + NAME + GAP - Math.abs(a.y - b.y)
      if (x <= 0 || y <= 0) return
      const [axis, overlap] = x < y && round < ROUNDS / 2 ? ['x', x] : ['y', y]
      const push = a[axis] < b[axis] ? -overlap / 2 : overlap / 2
      a[axis] += push
      b[axis] -= push
    }))
    for (const spot of fitted) {
      spot.x = Math.min(Math.max(spot.x, SIDE), width - SIDE)
      spot.y = Math.min(Math.max(spot.y, ABOVE), height - BELOW)
    }
  }
  return fitted
}

function range (values) {
  return [Math.min(...values), Math.max(...values)]
}

// The name as it is drawn. A node can give itself a long one.
function label ({ name }) {
  return name.length > LETTERS ? `${name.slice(0, LETTERS - 1)}…` : name
}

// About how many pixels the name and the note of a node take.
function wide (node) {
  return 7 * Math.max(label(node).length, node.note.length) + 10
}

// How far it is from the centre of a node to the end of it or of the name below,
// in the direction of x and y. half is half as wide as the name.
function edge ({ radius, half }, x, y) {
  const beside = Math.abs(x) * radius >= y * half
  return beside ? radius : Math.min((radius + NAME) / y, half / Math.abs(x))
}

// A line ends before it touches a node, and is left out if there is no room for it.
// Two between the same nodes run side by side.
function line (from, to, bond, both) {
  const length = Math.hypot(to.x - from.x, to.y - from.y) || 1
  const [x, y] = [(to.x - from.x) / length, (to.y - from.y) / length]
  const aside = both ? 5 : 0
  const [start, end] = [edge(from, x, y) + 4, length - edge(to, -x, -y) - 6]
  if (end <= start) return ''
  return shape('line', {
    class: `bond ${bond}`,
    x1: from.x + x * start - y * aside,
    y1: from.y + y * start + x * aside,
    x2: from.x + x * end - y * aside,
    y2: from.y + y * end + x * aside,
    'marker-end': 'url(#arrow)'
  })
}

function point (node, { x, y }, open) {
  const { id, name, note, kind, radius, listed } = node
  const drawn = shape('g', { class: `point ${kind}`, transform: `translate(${x} ${y})` },
    shape('title', {}, `${name} ${id}`),
    shape('circle', { r: radius }),
    shape('text', { y: radius + 17 }, label(node)),
    shape('text', { y: radius + 33, class: 'note' }, note))
  if (!listed) return drawn
  drawn.dataset.key = id
  drawn.setAttribute('role', 'button')
  drawn.setAttribute('tabindex', 0)
  drawn.setAttribute('aria-label', `${name}, ${note}`)
  drawn.onclick = () => open(id)
  drawn.onkeydown = (e) => {
    if (e.key !== 'Enter' && e.key !== ' ') return
    e.preventDefault() // or the key presses the button too that gets the focus
    open(id)
  }
  return drawn
}

function shape (tag, attributes, ...content) {
  const node = document.createElementNS('http://www.w3.org/2000/svg', tag)
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value)
  node.append(...content)
  return node
}
