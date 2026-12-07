// Requests to the RPC API of the node.

export async function api (cmd, params = {}) {
  const res = await fetch(`/api/v0/${cmd}?${new URLSearchParams(params)}`, { method: 'POST' })
  const text = await res.text()
  if (!res.ok) throw new Error(message(text) || res.statusText)
  return parse(text)
}

// Hands over the values of a slow response one by one, as they arrive.
export async function stream (cmd, onValue) {
  const res = await fetch(`/api/v0/${cmd}`, { method: 'POST' })
  if (!res.ok) throw new Error(message(await res.text()) || res.statusText)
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

// Sends files with their paths, so the node rebuilds the folders.
// fetch has no upload progress.
export function upload (parts, onProgress) {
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
