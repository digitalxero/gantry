const os = document.querySelector('#system')
const arch = document.querySelector('#arch')
if (os && arch) {
  const binary = document.querySelector('#binary')
  const checksum = document.querySelector('#checksum')
  const root = new URL('.', binary.href)
  const select = () => {
    const windows = os.value === 'windows'
    if (windows) arch.value = 'amd64'
    arch.querySelector('[value=arm64]').disabled = windows
    const name = 'gantry-' + os.value + '-' + arch.value + (windows ? '.exe' : '')
    binary.href = new URL(name, root).href
    binary.querySelector('span').textContent = name
    checksum.href = binary.href + '.sha256'
  }
  os.addEventListener('change', select)
  arch.addEventListener('change', select)
  select()
}
for (const button of document.querySelectorAll('[data-copy]')) {
  button.addEventListener('click', async () => {
    const command = button.previousElementSibling
    try {
      await navigator.clipboard.writeText(command.textContent)
      button.textContent = 'Copied'
    } catch {
      getSelection().selectAllChildren(command)
      button.textContent = 'Selected'
    }
    setTimeout(() => {
      button.textContent = 'Copy'
    }, 2000)
  })
}
