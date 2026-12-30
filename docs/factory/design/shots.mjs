// Takes a picture of every page of the panel, on a desktop, on a phone and in the dark.
// look.sh starts it: node shots.mjs <link that `panel --local` prints> <folder>
import { createRequire } from 'node:module'
import { mkdirSync } from 'node:fs'
const { chromium } = createRequire(process.env.NODE_PATH + '/x.js')('playwright')

const [link, out] = process.argv.slice(2)
const root = new URL(link).origin
const pages = {
  jobs: '/', 'job-merged': '/job?key=SHOP-112', 'job-repair': '/job?key=SHOP-120', 'job-waits': '/job?key=SHOP-118',
  'job-broken': '/job?key=SHOP-116', approvals: '/approvals', results: '/results', cost: '/cost', autonomy: '/autonomy',
  log: '/log', setup: '/setup', project: '/setup/project?n=0', automation: '/setup/automation?n=0', models: '/setup/models', limits: '/setup/limits',
}
const only = (process.env.ONLY || '').split(',').filter(Boolean)
mkdirSync(out, { recursive: true })
const browser = await chromium.launch()
const first = await browser.newContext()
await (await first.newPage()).goto(link)
const storageState = await first.storageState()
let wide = 0
for (const [view, options] of Object.entries({
  desktop: { viewport: { width: 1440, height: 900 } },
  phone: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2 },
  dark: { viewport: { width: 1440, height: 900 }, colorScheme: 'dark' },
})) {
  const context = await browser.newContext({ storageState, ...options })
  const page = await context.newPage()
  page.on('console', m => m.type() === 'error' && console.log(view, page.url(), m.text()))
  for (const [name, path] of Object.entries(pages)) {
    if (only.length && !only.includes(name)) continue
    const answer = await page.goto(root + path)
    if (answer.status() !== 200) console.log(view, name, 'status', answer.status())
    // The header names the user of this machine, and the pictures may become public.
    await page.evaluate(() => { for (const e of document.querySelectorAll('header *')) for (const n of e.childNodes) if (n.nodeType === 3) n.data = n.data.replace(/local:[^\s,]+/, 'local:mara') })
    const over = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    if (over > 0) { wide++; console.log(view, name, over + ' px too wide') }
    await page.screenshot({ path: `${out}/${name}-${view}.png`, fullPage: true })
  }
  await context.close()
}
await browser.close()
console.log(wide ? wide + ' pages are too wide' : 'no page is too wide')
