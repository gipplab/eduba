// Elements, icons and dialogs.

export const $ = (id) => document.getElementById(id)

export function el (tag, className, text) {
  const node = document.createElement(tag)
  if (className) node.className = className
  if (text !== undefined) node.textContent = text
  return node
}

const ICONS = {
  file: 'M4 2.5h5l3 3v8h-8zM9 2.5v3h3',
  folder: 'M2.5 4h4l1.5 1.5h5.5v7h-11z',
  node: 'M2.5 7.5L8 3l5.5 4.5M4 6.5v6.5h8v-6.5',
  cid: 'M2.5 10.5V8a5.5 5.5 0 0 1 8.25-4.76M13.2 6.1a5.5 5.5 0 0 1 .3 1.9c0 1.2-.1 2.2-.4 3.2M4.6 13.2c.45-1.5.65-3.2.65-5.2a2.75 2.75 0 0 1 5.5 0c0 1.3-.1 2.4-.35 3.5M8 8c0 2.2-.3 4-.9 5.6',
  link: 'M6.5 9.5l3-3M7.5 4.5l1-1a2.5 2.5 0 0 1 3.5 3.5l-1 1M8.5 11.5l-1 1a2.5 2.5 0 0 1-3.5-3.5l1-1',
  done: 'M3 8.5l3.5 3.5 6.5-7',
  remove: 'M4 4l8 8M12 4l-8 8',
  edit: 'M3 13h2.5l7-7-2.5-2.5-7 7zM9 5l2.5 2.5',
  invite: 'M2.5 4h11v8.5h-11zM2.5 4.5l5.5 4.5 5.5-4.5',
  replicate: 'M3 5.5h4.5L10 8v5.5H3zM6 5.5v-3h4.5L13 5v5.5h-3',
  collaborate: 'M9.5 8a3.5 3.5 0 1 1-7 0 3.5 3.5 0 0 1 7 0zM13.5 8a3.5 3.5 0 1 1-7 0 3.5 3.5 0 0 1 7 0z',
  trust: 'M8.5 5.5a3 3 0 1 1-6 0 3 3 0 0 1 6 0zM13.5 5.5a3 3 0 1 1-6 0 3 3 0 0 1 6 0zM11 10.5a3 3 0 1 1-6 0 3 3 0 0 1 6 0z',
  ai: 'M7 2.5c.6 3.2 1.8 4.4 5 5-3.2.6-4.4 1.8-5 5-.6-3.2-1.8-4.4-5-5 3.2-.6 4.4-1.8 5-5zM13 11v3M11.5 12.5h3',
  refresh: 'M14.7 3.3v3.6h-3.6M13.2 9.9a5.4 5.4 0 1 1-1.27-5.62l2.77 2.62'
}

export function icon (name) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  const path = document.createElementNS(svg.namespaceURI, 'path')
  svg.setAttribute('viewBox', '0 0 16 16')
  path.setAttribute('d', ICONS[name])
  svg.append(path)
  return svg
}

// A button that shows only an icon.
export function action (name, label) {
  const button = el('button', 'icon')
  button.type = 'button'
  button.dataset.key = name
  button.title = label
  button.ariaLabel = label
  button.append(icon(name))
  return button
}

// Browsers give a page the clipboard only on the device it came from or over
// HTTPS. A page that was reached another way copies out of a field.
function write (text) {
  if (navigator.clipboard) return navigator.clipboard.writeText(text)
  const focused = document.activeElement
  const field = el('textarea', 'unseen')
  field.value = text
  field.readOnly = true
  document.body.append(field)
  field.select()
  const copied = document.execCommand('copy')
  field.remove()
  focused?.focus()
  if (!copied) throw new Error('the browser did not copy')
}

// Copies a text and marks the button as copied for a moment. How that shows
// is up to the stylesheet.
export async function copy (button, text) {
  await write(text)
  button.classList.add('copied')
  setTimeout(() => button.classList.remove('copied'), 1500)
}

export function copyOnClick (button, text) {
  button.onclick = () => copy(button, text())
}

// An icon that copies a text and turns into a tick once it has.
export function copier (name, label, text) {
  const button = action(name, label)
  button.append(icon('done'))
  copyOnClick(button, text)
  return button
}

// Replaces the rows of a list and keeps the keyboard focus. Rows and the
// controls in them are recognised by the key in their dataset. If the control is
// gone, the focus goes to its row, or to the row that took its place.
export function redraw (list, rows) {
  const control = list.contains(document.activeElement) ? document.activeElement : undefined
  const before = control?.closest('tr')
  const index = [...list.rows].indexOf(before)
  list.replaceChildren(...rows)
  if (!before) return

  const row = rows.find((tr) => tr.dataset.key === before.dataset.key)
  const again = [...row?.querySelectorAll('[data-key]') ?? []].find((other) => other.dataset.key === control.dataset.key)
  const next = again ?? row ?? rows[Math.min(index, rows.length - 1)]
  if (!next) return
  if (!again) next.tabIndex = -1
  next.focus({ preventScroll: true })
}

// Resolves once no dialog is open, so that nobody loses what they are typing.
export async function dialogsClosed () {
  for (let open; (open = document.querySelector('dialog[open]'));) {
    await new Promise((resolve) => open.addEventListener('close', resolve, { once: true }))
  }
}

// Opens a dialog. Resolves with the value of the button that closed it, which
// is empty when it was dismissed.
export function openDialog (dialog) {
  dialog.returnValue = ''
  dialog.showModal()
  return new Promise((resolve) => { dialog.onclose = () => resolve(dialog.returnValue) })
}

// Has a click next to a dialog, which lands on the dialog itself, dismiss it. One
// that only ends there has selected text.
export function dismissOutside (dialog) {
  let outside = false
  dialog.onpointerdown = (e) => { outside = e.target === dialog }
  dialog.onclick = (e) => { if (outside && e.target === dialog) dialog.close() }
}

// Asks in a dialog. A choice is a value, a label and whether it is hard to undo.
// Resolves with the chosen value, which is empty when the dialog is dismissed.
export function ask (question, choices) {
  $('question').textContent = question
  $('choices').replaceChildren(...choices.map(([value, label, risky]) => {
    const button = el('button', risky ? 'risky' : '', label)
    button.value = value
    return button
  }))
  return openDialog($('ask'))
}

// Asks for a name in a dialog with one field. Resolves with the name the user
// gives, or with nothing when the dialog is dismissed.
export async function askName (dialog, suggested) {
  const field = dialog.querySelector('input')
  field.value = suggested
  const closed = openDialog(dialog)
  field.select()
  return await closed ? field.value.trim() : undefined
}
