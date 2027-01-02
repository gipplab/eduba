// Requests to the RPC API of the node.

async function request (cmd, params = {}, body) {
  const res = await fetch(`/api/v0/${cmd}?${new URLSearchParams(params)}`, { method: 'POST', body })
  if (!res.ok) throw new Error(message(await res.text()) || res.statusText)
  return res
}

export async function api (cmd, params) {
  const res = await request(cmd, params)
  return parse(await res.text())
}

// Sends a text as a file, which keeps it out of the address and so out of logs.
export async function send (cmd, text) {
  const body = new FormData()
  body.append('file', new Blob([text]))
  await request(cmd, {}, body)
}

// Hands over the values of a slow response one by one, as they arrive.
export async function stream (cmd, params, onValue) {
  const res = await request(cmd, params)
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader()
  let rest = ''
  for (;;) {
    const { value, done } = await reader.read()
    if (done) return
    const lines = (rest + value).split('\n')
    rest = lines.pop()
    for (const line of lines.filter(Boolean)) onValue(JSON.parse(line))
  }
}

// Lets at most size calls of fn run at a time, the others wait for their turn.
// A browser sends only six requests to the node side by side.
export function limit (size, fn) {
  const waiting = []
  let running = 0
  return async (...args) => {
    if (running < size) running++
    else await new Promise((resolve) => waiting.push(resolve))
    try {
      return await fn(...args)
    } finally {
      if (waiting.length > 0) waiting.shift()()
      else running--
    }
  }
}

// Sends files with their paths, so the node rebuilds the folders. options are
// those of "ipfs add". fetch has no upload progress.
export function upload (parts, onProgress, options = {}) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', `/api/v0/add?${new URLSearchParams({ progress: false, ...options })}`)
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
